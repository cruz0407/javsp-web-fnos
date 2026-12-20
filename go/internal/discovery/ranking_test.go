package discovery

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func makeRows(prefix string, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 1; i <= count; i++ {
		rows = append(rows, map[string]any{
			"rank": i, "code": prefix + "-" + pad3(i), "title": prefix + " title",
			"source_url": "https://www.f101w.com/cn/vl_detail.php?id=" + pad3(i), "cover": "",
		})
	}
	return rows
}

func pad3(n int) string {
	s := "000" + itoa(n)
	return s[len(s)-3:]
}

func pageURL(source, period string, page int) string {
	return RankingPageURL(source, period, page)
}

func seedComplete(t *testing.T, cache *RankingCache, source, period, prefix string, count int) map[string]any {
	t.Helper()
	chart, err := cache.ImportItems(source, period, makeRows(prefix, count), pageURL(source, period, 1), "", "full", 1)
	if err != nil {
		t.Fatalf("seed complete %s/%s: %v", source, period, err)
	}
	return chart
}

func seedSnapshot(t *testing.T, cache *RankingCache, source, period, prefix string, count int) map[string]any {
	t.Helper()
	chart, err := cache.ImportItems(source, period, makeRows(prefix, count), pageURL(source, period, 1), "", "first_page", 1)
	if err != nil {
		t.Fatalf("seed snapshot %s/%s: %v", source, period, err)
	}
	return chart
}

func storedEntries(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestChallengeRefreshKeepsLastGoodItemsAndNeverStoresChallengePage(t *testing.T) {
	path := t.TempDir() + "/rankings-cache.json"
	now := 10000.0
	calls := []string{}
	fail := false
	cache := NewRankingCache(path, func(url string) (string, error) {
		calls = append(calls, url)
		if fail {
			return "", NewSourceError("javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
		}
		return javdbBoard(movieCard("ABC-001", "First", "first")), nil
	})
	cache.Clock = func() float64 { return now }
	cache.TTL = 60
	period := "weekly"
	first, err := cache.Get("javdb", &period, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(first["items"].([]any)) != 1 || first["stale"] != false || first["error_code"] != "" {
		t.Fatalf("first = %#v", first)
	}
	fail = true
	now = 10000 + 61
	stale, err := cache.Get("javdb", &period, true)
	if err != nil {
		t.Fatalf("refresh challenge should return stale chart, got error: %v", err)
	}
	if stale["stale"] != true || stale["error_code"] != "challenge" || len(stale["items"].([]any)) != 1 {
		t.Fatalf("stale = %#v", stale)
	}
	entries := storedEntries(t, path)
	entry := entries["javdb:weekly"].(map[string]any)
	if entry["error_code"] != "challenge" || len(entry["items"].([]any)) != 1 {
		t.Fatalf("stored entry = %#v", entry)
	}
	raw, _ := json.Marshal(entries)
	if strings.Contains(string(raw), "Just a moment") {
		t.Fatalf("challenge page stored: %s", raw)
	}
	// Throttled for 60 seconds: no new fetch.
	countBefore := len(calls)
	now = 10000 + 61 + 30
	throttled, err := cache.Get("javdb", &period, false)
	if err != nil {
		t.Fatal(err)
	}
	if throttled["stale"] != true || len(calls) != countBefore {
		t.Fatalf("throttle broken: calls=%d stale=%#v", len(calls), throttled)
	}
	// After the throttle window a normal request retries and clears the error.
	fail = false
	now += 61
	recovered, err := cache.Get("javdb", &period, false)
	if err != nil {
		t.Fatal(err)
	}
	if recovered["stale"] != false || recovered["error_code"] != "" || len(calls) != countBefore+1 {
		t.Fatalf("recovery = %#v calls=%d", recovered, len(calls))
	}
}

func TestCacheFailureWithoutEntryRaisesAndThrottles(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	now := 500.0
	calls := 0
	cache := NewRankingCache(path, func(string) (string, error) {
		calls++
		return "", NewSourceError("javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
	})
	cache.Clock = func() float64 { return now }
	period := "daily"
	_, err := cache.Get("javdb", &period, false)
	if err == nil {
		t.Fatal("expected challenge error")
	}
	if src := sourceErrorOf(err); src == nil || src.Code != "challenge" {
		t.Fatalf("error = %v", err)
	}
	now += 30
	_, err = cache.Get("javdb", &period, false)
	if err == nil || calls != 1 {
		t.Fatalf("throttle failed: calls=%d err=%v", calls, err)
	}
	now += 31
	_, _ = cache.Get("javdb", &period, false)
	if calls != 2 {
		t.Fatalf("after throttle calls = %d", calls)
	}
}

func TestStoreVsFirstPageKeepsFourBoardsSeparate(t *testing.T) {
	path := t.TempDir() + "/rankings-cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("network must not be used", 0, "offline") })
	cache.Clock = func() float64 { return 20000 }
	cache.TTL = 60
	boards := []struct {
		source, period, old, fresh string
	}{
		{"javlibrary_top", "monthly", "MONO", "MONN"},
		{"javlibrary_top", "all", "ALLO", "ALLN"},
		{"javlibrary_wanted", "monthly", "WANO", "WANN"},
		{"javlibrary_wanted", "all", "WTAO", "WTAN"},
	}
	for _, board := range boards {
		seedComplete(t, cache, board.source, board.period, board.old, 250)
		seedSnapshot(t, cache, board.source, board.period, board.fresh, 25)
	}
	entries := storedEntries(t, path)
	if len(entries) != 8 {
		t.Fatalf("expected 8 entries, got %d", len(entries))
	}
	for _, board := range boards {
		complete := cache.Peek(board.source, board.period)
		snapshot := cache.FirstPage(board.source, board.period)
		if complete == nil || snapshot == nil {
			t.Fatalf("missing board %s/%s", board.source, board.period)
		}
		completeItems := complete["items"].([]any)
		if completeItems[0].(map[string]any)["code"] != board.old+"-001" || len(completeItems) != 250 || complete["is_complete"] != true {
			t.Fatalf("complete %s/%s = %#v", board.source, board.period, complete)
		}
		snapshotItems := snapshot["items"].([]any)
		if snapshotItems[0].(map[string]any)["code"] != board.fresh+"-001" || len(snapshotItems) != 25 {
			t.Fatalf("snapshot %s/%s = %#v", board.source, board.period, snapshot)
		}
		if snapshot["import_scope"] != "first_page" || itoa25(snapshot["imported_page"]) != "1" ||
			itoa25(snapshot["imported_count"]) != "25" || itoa25(snapshot["total_items"]) != "25" ||
			snapshot["is_complete"] != false || snapshot["import_origin"] != "browser" {
			t.Fatalf("snapshot metadata = %#v", snapshot)
		}
	}
}

func TestFirstPageSnapshotsNeverRewriteCompleteHistory(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	cache.Clock = func() float64 { return 20000 }
	seedComplete(t, cache, "javlibrary_top", "monthly", "OLD", 5)
	before := storedEntries(t, path)["javlibrary_top:monthly"]
	first := seedSnapshot(t, cache, "javlibrary_top", "monthly", "FIRST", 5)
	if first["is_complete"] != false {
		t.Fatalf("first = %#v", first)
	}
	afterFirst := storedEntries(t, path)
	if !jsonEqual(afterFirst["javlibrary_top:monthly"], before) {
		t.Fatal("first_page import rewrote complete history")
	}
	second := seedSnapshot(t, cache, "javlibrary_top", "monthly", "SECOND", 5)
	if second["items"].([]any)[0].(map[string]any)["code"] != "SECOND-001" {
		t.Fatalf("second snapshot = %#v", second)
	}
	afterSecond := storedEntries(t, path)
	if !jsonEqual(afterSecond["javlibrary_top:monthly"], before) {
		t.Fatal("second first_page import rewrote complete history")
	}
	snapshotKey := afterSecond["javlibrary_top:monthly:first_page"].(map[string]any)
	if snapshotKey["items"].([]any)[0].(map[string]any)["code"] != "SECOND-001" {
		t.Fatalf("first_page key = %#v", snapshotKey)
	}
}

func itoa25(v any) string {
	switch n := v.(type) {
	case int:
		return itoa(n)
	case int64:
		return itoa(int(n))
	case float64:
		return itoa(int(n))
	case json.Number:
		return n.String()
	}
	return ""
}

func jsonEqual(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

func TestVerifiedFirstPageKeepsCompleteAndMarksOrigin(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	cache.Clock = func() float64 { return 20000 }
	page := javlibraryPage([]string{"NEW-001"})
	for _, board := range [][2]string{{"javlibrary_top", "monthly"}, {"javlibrary_top", "all"}, {"javlibrary_wanted", "monthly"}, {"javlibrary_wanted", "all"}} {
		source, period := board[0], board[1]
		seedComplete(t, cache, source, period, "OLD", 5)
		before := storedEntries(t, path)[source+":"+period]
		chart, err := cache.ImportVerified(source, period, page, pageURL(source, period, 1), 1, nil, nil, "op-1")
		if err != nil {
			t.Fatalf("import verified %s/%s: %v", source, period, err)
		}
		if chart["import_origin"] != "verification" || chart["items"].([]any)[0].(map[string]any)["code"] != "NEW-001" || chart["is_complete"] != false {
			t.Fatalf("chart = %#v", chart)
		}
		if !jsonEqual(storedEntries(t, path)[source+":"+period], before) {
			t.Fatalf("verified first page rewrote complete board for %s/%s", source, period)
		}
		snapshot := cache.FirstPage(source, period)
		if snapshot["import_origin"] != "verification" || snapshot["import_scope"] != "first_page" {
			t.Fatalf("snapshot = %#v", snapshot)
		}
		if snapshot["operation_id"] != "op-1" {
			t.Fatalf("operation_id lost: %#v", snapshot)
		}
	}
}

func TestVerifiedImportValidationErrors(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", NewSourceError("no network", 0, "offline") })
	page := javlibraryPage([]string{"NEW-001"})
	if _, err := cache.ImportVerified("javlibrary_top", "monthly", page, pageURL("javlibrary_top", "monthly", 1), 2, nil, nil, ""); err == nil || !strings.Contains(err.Error(), "只支持榜单首页") {
		t.Fatalf("page != 1 error = %v", err)
	}
	if _, err := cache.VerifiedPageRows("javlibrary_top", "monthly", page, pageURL("javlibrary_top", "all", 1), 1, false); err == nil || sourceErrorOf(err) == nil || sourceErrorOf(err).Code != "page" {
		t.Fatalf("url mismatch error = %v", err)
	}
	if _, err := cache.VerifiedPageRows("javlibrary_top", "monthly", "<title>Just a moment...</title>", pageURL("javlibrary_top", "monthly", 1), 1, false); err == nil || sourceErrorOf(err).Code != "challenge" {
		t.Fatalf("challenge content error = %v", err)
	}
	if _, err := cache.VerifiedPageRows("javdb", "daily", page, pageURL("javdb", "daily", 1), 1, false); err == nil || !IsSelectionError(err) && sourceErrorOf(err) == nil {
		t.Fatalf("javdb wrong table error = %v", err)
	}
	if _, err := cache.VerifiedPageRows("unknown", "daily", page, pageURL("unknown", "daily", 1), 1, false); err == nil || !IsSelectionError(err) {
		t.Fatalf("unknown source error = %v", err)
	}
	if _, err := cache.VerifiedPageRows("javdb", "daily", `<html><h3 class="main-title">R</h3><div class="empty-message">none</div></html>`, pageURL("javdb", "daily", 1), 1, false); err == nil || sourceErrorOf(err) == nil || sourceErrorOf(err).Code != "not_indexed" {
		t.Fatalf("empty validated rows error = %v", err)
	}
}

func TestImportItemsValidation(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", nil })
	if _, err := cache.ImportItems("javdb", "all", makeRows("ABC", 1), "", "", "full", 1); err == nil || !strings.Contains(err.Error(), "不支持的榜单周期") {
		t.Fatalf("bad period error = %v", err)
	}
	if _, err := cache.ImportItems("javdb", "daily", makeRows("ABC", 1), "", "", "weird", 1); err == nil || !strings.Contains(err.Error(), "不支持的导入范围") {
		t.Fatalf("bad scope error = %v", err)
	}
	if _, err := cache.ImportItems("javlibrary_top", "monthly", makeRows("ABC", 1), "", "", "first_page", 2); err == nil || !strings.Contains(err.Error(), "首页回传必须使用第 1 页") {
		t.Fatalf("first_page page error = %v", err)
	}
	if _, err := cache.ImportItems("javdb", "daily", []any{}, "", "", "full", 1); err == nil || !strings.Contains(err.Error(), "导入榜单没有可识别的番号") {
		t.Fatalf("empty import error = %v", err)
	}
	// javdb is not paged: full write has no first-page snapshot.
	if chart, err := cache.ImportItems("javdb", "weekly", makeRows("JAVDB", 3), pageURL("javdb", "weekly", 1), "admin", "full", 1); err != nil || chart["is_complete"] != true || cache.FirstPage("javdb", "weekly") != nil {
		t.Fatalf("javdb import = %#v, %v", chart, err)
	}
}

func TestGetUsesVerifiedFirstPageWithoutFetch(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	fetches := 0
	cache := NewRankingCache(path, func(string) (string, error) {
		fetches++
		return "", NewSourceError("should not fetch", 0, "offline")
	})
	cache.Clock = func() float64 { return 5000 }
	cache.TTL = 3600
	page := javlibraryPage([]string{"NEW-001"})
	if _, err := cache.ImportVerified("javlibrary_top", "monthly", page, pageURL("javlibrary_top", "monthly", 1), 1, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	period := "monthly"
	chart, err := cache.Get("javlibrary_top", &period, false)
	if err != nil {
		t.Fatalf("get using verified snapshot: %v", err)
	}
	if fetches != 0 {
		t.Fatalf("fetches = %d, want 0", fetches)
	}
	if chart["items"].([]any)[0].(map[string]any)["code"] != "NEW-001" || chart["is_complete"] != false {
		t.Fatalf("chart = %#v", chart)
	}
}

func TestGetSelectionErrorsAndPeekFirstPage(t *testing.T) {
	path := t.TempDir() + "/cache.json"
	cache := NewRankingCache(path, func(string) (string, error) { return "", nil })
	if _, err := cache.Get("nope", nil, false); err == nil || !strings.Contains(err.Error(), "未知或未启用的榜单来源") {
		t.Fatalf("unknown source = %v", err)
	}
	period := "all"
	if _, err := cache.Get("javdb", &period, false); err == nil || !strings.Contains(err.Error(), "不支持的榜单周期") {
		t.Fatalf("bad period = %v", err)
	}
	if cache.FirstPage("javdb", "all") != nil {
		t.Fatal("invalid period first_page must be nil")
	}
	// Default period selection: javdb -> daily, javlibrary_top -> monthly.
	seedComplete(t, cache, "javdb", "daily", "DEF", 1)
	chart, err := cache.Get("javdb", nil, false)
	if err != nil || chart["period"] != "daily" {
		t.Fatalf("default period = %#v, %v", chart, err)
	}
}

func TestPagedRankingPartialAndHardFailure(t *testing.T) {
	page1 := javlibraryPage([]string{"AAA-001", "AAA-002"})
	calls := 0
	cache := NewRankingCache(t.TempDir()+"/cache.json", func(url string) (string, error) {
		calls++
		if strings.Contains(url, "page=2") {
			return "", NewSourceError("page 2 failed", 503, "unavailable")
		}
		return page1, nil
	})
	period := "monthly"
	// JavLibrary does not allow partial pagination: page 2 failure fails the board.
	_, err := cache.Get("javlibrary_top", &period, false)
	if err == nil || !strings.Contains(err.Error(), "page 2 failed") {
		t.Fatalf("javlibrary partial error = %v", err)
	}
	if calls == 0 {
		t.Fatal("expected fetch attempts")
	}
	// MissAV keeps partial pagination.
	missCalls := 0
	cache2 := NewRankingCache(t.TempDir()+"/cache.json", func(url string) (string, error) {
		missCalls++
		if strings.Contains(url, "page=2") {
			return "", NewSourceError("page 2 failed", 503, "unavailable")
		}
		card := `<div class="thumbnail group"><a href="/en/abc-001" alt="ABC-001"><img data-src="https://cdn.surrit.com/a.jpg"></a><div class="text-secondary">T</div></div>`
		return `<html>` + card + `</html>`, nil
	})
	day := "daily"
	chart, err := cache2.Get("more_hot", &day, false)
	if err != nil || len(chart["items"].([]any)) != 1 || missCalls < 2 {
		t.Fatalf("missav partial = %#v, %v calls=%d", chart, err, missCalls)
	}
}
