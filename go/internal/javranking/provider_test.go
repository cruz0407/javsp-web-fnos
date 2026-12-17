package javranking

import (
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/discovery"
)

func newTestCache(path string, clock float64, ttl float64) *discovery.RankingCache {
	cache := discovery.NewRankingCache(path, nil)
	cache.Clock = func() float64 { return clock }
	cache.TTL = ttl
	return cache
}

func chartRows(t *testing.T, chart map[string]any) [][2]string {
	t.Helper()
	items, _ := chart["items"].([]any)
	rows := make([][2]string, 0, len(items))
	for _, item := range items {
		row, _ := item.(map[string]any)
		rows = append(rows, [2]string{rowText(row["rank"]), rowText(row["code"])})
	}
	return rows
}

func TestProviderRegistersMonthsAndCacheKeysUseSourcePeriod(t *testing.T) {
	setMonthlyMin(t, 1)
	dir := t.TempDir()
	monthsPath := dir + "/months.json"
	cachePath := dir + "/rankings-cache.json"
	index := monthIndexMarkdown([]string{"2026-11", "2026-10"})
	bodies := map[string]string{
		"2026-11": markdown("dmm-monthly-2026-11", [][4]string{
			{"1", "MON-001", "First", "11"}, {"2", "MON-002", "Second", "12"},
		}, "榜单"),
		"2026-10": markdown("dmm-monthly-2026-10", [][4]string{{"1", "OLD-001", "First", "13"}}, "榜单"),
	}
	var calls []string
	fetchMD := func(url string) (string, error) {
		calls = append(calls, url)
		if strings.HasSuffix(url, "index.md") {
			return index, nil
		}
		slug := url[strings.Index(url, "dmm-monthly-"):]
		period := strings.TrimSuffix(strings.TrimPrefix(slug, "dmm-monthly-"), ".md")
		return bodies[period], nil
	}
	provider := NewProvider(ProviderConfig{
		FetchMD:     fetchMD,
		FetchDetail: func(string) (string, error) { return "", nil },
		FetchPage:   func(string) (string, error) { return "", nil },
		MonthsPath:  monthsPath,
		MonthsFetch: fetchMD,
		Clock:       func() float64 { return 10000 },
	})
	cache := newTestCache(cachePath, 10000, 60)
	cache.RegisterProvider(provider)

	sources := map[string]map[string]any{}
	for _, info := range cache.Sources() {
		sources[info["id"].(string)] = info
	}
	monthly, ok := sources[MonthlySource]
	if !ok {
		t.Fatalf("monthly source missing from %v", sources)
	}
	periods, _ := monthly["periods"].([]string)
	if !equalStrings(periods, []string{"2026-11", "2026-10"}) || monthly["default_period"] != "2026-11" {
		t.Fatalf("monthly source = %v", monthly)
	}
	chart, err := cache.Get(MonthlySource, nil, false)
	if err != nil {
		t.Fatalf("Get monthly: %v", err)
	}
	if chart["period"] != "2026-11" || chart["source_url"] != Base+"dmm-monthly-2026-11/" {
		t.Fatalf("chart = %v / %v", chart["period"], chart["source_url"])
	}
	if rows := chartRows(t, chart); len(rows) != 2 || rows[0] != [2]string{"1", "MON-001"} || rows[1] != [2]string{"2", "MON-002"} {
		t.Fatalf("rows = %v", rows)
	}
	stored := storedMap(t, cachePath)
	entry, _ := stored["javranking_dmm_monthly:2026-11"].(map[string]any)
	if entry["period"] != "2026-11" {
		t.Fatalf("stored entry = %v", stored)
	}
	// Unknown or malformed months are selection errors before any fetch.
	if _, err := cache.Get(MonthlySource, strPtr("2026-09"), false); err == nil || !discovery.IsSelectionError(err) {
		t.Fatalf("unknown month err = %v", err)
	}
	if _, err := cache.Get(MonthlySource, strPtr("2026-13"), false); err == nil || !discovery.IsSelectionError(err) {
		t.Fatalf("invalid month err = %v", err)
	}
	// The provider itself reports the frozen monthly message as SourceError.
	if _, err := provider.Fetch(MonthlySource, "2026-09"); err == nil || !discovery.IsSourceError(err) ||
		!strings.Contains(err.Error(), "没有该月份") {
		t.Fatalf("provider.Fetch unknown month err = %v", err)
	}
	if url := provider.URL(MonthlySource, "2026-10"); url != Base+"dmm-monthly-2026-10/" {
		t.Fatalf("provider URL = %q", url)
	}
	if url := provider.URL(MonthlySource, "2026-13"); url != "" {
		t.Fatalf("provider URL invalid = %q", url)
	}
	foundIndex := false
	for _, url := range calls {
		if url == IndexURL {
			foundIndex = true
		}
	}
	if !foundIndex {
		t.Fatalf("index was never fetched: %v", calls)
	}
	// The listed months were persisted for the next process.
	monthsFile := storedMap(t, monthsPath)
	storedMonths, _ := monthsFile["months"].([]any)
	if len(storedMonths) != 2 || storedMonths[0] != "2026-11" || storedMonths[1] != "2026-10" {
		t.Fatalf("months file = %v", monthsFile)
	}
}

func TestProviderSeamExposesFourSourcesAndAllUseSharedCache(t *testing.T) {
	setMinItems(t, map[string]int{"dmm_weekly": 1, "weekly_hot": 1, "javlibrary": 1, "awarded": 1})
	setDetailDelay(t, 0)
	cachePath := t.TempDir() + "/rankings-cache.json"
	boardCover := "https://static.javranking.cc/video/cover/501.webp"
	fetchMD := func(url string) (string, error) {
		if strings.HasSuffix(url, AwardedSlug+".md") {
			return awardedMarkdown(idList(100)), nil
		}
		slug := strings.TrimSuffix(url[strings.LastIndex(url, "/")+1:], ".md")
		return markdown(slug, [][4]string{{"1", "ABC-001", "First", "1"}}, "榜单"), nil
	}
	fetchDetail := func(url string) (string, error) {
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		key := parts[len(parts)-1]
		return detailHTML("AAA-"+key, "https://static.javranking.cc/video/cover/"+key+".webp"), nil
	}
	provider := NewProvider(ProviderConfig{
		FetchMD:     fetchMD,
		FetchDetail: fetchDetail,
		FetchPage: func(string) (string, error) {
			return boardPageHTML(map[string]string{"ABC-001": boardCover}), nil
		},
		Sleep: noSleep,
	})
	cache := newTestCache(cachePath, 10000, 3600)
	cache.RegisterProvider(provider)
	sources := map[string]map[string]any{}
	var javrankingIDs []string
	for _, info := range cache.Sources() {
		id, _ := info["id"].(string)
		sources[id] = info
		if strings.HasPrefix(id, "javranking_") && id != MonthlySource {
			javrankingIDs = append(javrankingIDs, id)
		}
	}
	wantIDs := []string{"javranking_dmm_weekly", "javranking_weekly_hot", "javranking_javlibrary", "javranking_awarded"}
	if !equalStrings(javrankingIDs, wantIDs) {
		t.Fatalf("javranking sources = %v want %v", javrankingIDs, wantIDs)
	}
	periods, _ := sources[MonthlySource]["periods"].([]string)
	if len(periods) != 0 {
		t.Fatalf("monthly periods without fetch = %v", periods)
	}
	for _, board := range Boards {
		source := SourceID(board)
		info := sources[source]
		declared, _ := info["periods"].([]string)
		if !equalStrings(declared, []string{"all"}) || info["default_period"] != "all" {
			t.Fatalf("source %s = %v", source, info)
		}
		chart, err := cache.Get(source, nil, false)
		if err != nil {
			t.Fatalf("Get %s: %v", source, err)
		}
		if chart["source"] != source || chart["period"] != "all" {
			t.Fatalf("chart %s = %v/%v", source, chart["source"], chart["period"])
		}
		if chart["source_url"] != BoardPageURL(board) {
			t.Fatalf("chart %s url = %v want %v", source, chart["source_url"], BoardPageURL(board))
		}
		items, _ := chart["items"].([]any)
		wantCount := 1
		if board.List == "awarded" {
			wantCount = 100
		}
		if len(items) != wantCount {
			t.Fatalf("chart %s items = %d want %d", source, len(items), wantCount)
		}
		first, _ := items[0].(map[string]any)
		cover, _ := first["cover"].(string)
		if !strings.HasPrefix(cover, "https://static.javranking.cc/video/cover/") {
			t.Fatalf("chart %s first cover = %q", source, cover)
		}
	}
}

func TestUnknownPeriodIsRejectedBeforeFetch(t *testing.T) {
	fetched := false
	provider := NewProvider(ProviderConfig{
		FetchMD: func(string) (string, error) {
			fetched = true
			return "", javError("boom")
		},
	})
	cache := newTestCache(t.TempDir()+"/rankings-cache.json", 10000, 60)
	cache.RegisterProvider(provider)
	if _, err := cache.Get("javranking_dmm_weekly", strPtr("weekly"), false); err == nil || !discovery.IsSelectionError(err) {
		t.Fatalf("unknown period err = %v", err)
	}
	if fetched {
		t.Fatal("fetch ran before period validation")
	}
}

func TestCacheHitTTLAndEmptyResponseKeepLastSuccess(t *testing.T) {
	setMinItems(t, map[string]int{"dmm_weekly": 1})
	now := 10000.0
	path := t.TempDir() + "/rankings-cache.json"
	valid := markdown("dmm-weekly", [][4]string{
		{"1", "ABC-001", "First", "1"}, {"3", "DEF-2", "Second", "2"},
	}, "榜单")
	pages := []any{valid, "", javError("JavRanking 返回 HTTP 504")}
	fetch := func(string) (string, error) {
		page := pages[0]
		pages = pages[1:]
		if err, ok := page.(error); ok {
			return "", err
		}
		return page.(string), nil
	}
	newProvider := func(fn func(string) (string, error)) *Provider {
		return NewProvider(ProviderConfig{
			FetchMD:     fn,
			FetchDetail: func(string) (string, error) { return "", nil },
			FetchPage:   func(string) (string, error) { return "", nil },
		})
	}
	cache := discovery.NewRankingCache(path, nil)
	cache.Clock = func() float64 { return now }
	cache.TTL = 60
	cache.RegisterProvider(newProvider(fetch))
	first, err := cache.Get("javranking_dmm_weekly", strPtr("all"), false)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if rows := chartRows(t, first); len(rows) != 2 || rows[0] != [2]string{"1", "ABC-001"} || rows[1] != [2]string{"3", "DEF-2"} {
		t.Fatalf("first rows = %v", rows)
	}
	stored := storedMap(t, path)
	entry, _ := stored["javranking_dmm_weekly:all"].(map[string]any)
	if entry["source"] != "javranking_dmm_weekly" || entry["period"] != "all" {
		t.Fatalf("stored = %v", entry)
	}
	now += 59
	hit, err := cache.Get("javranking_dmm_weekly", strPtr("all"), false)
	if err != nil {
		t.Fatalf("hit Get: %v", err)
	}
	if hit["fetched_at"] != first["fetched_at"] || len(chartRows(t, hit)) != 2 {
		t.Fatalf("hit = %v", hit)
	}
	now++
	empty, err := cache.Get("javranking_dmm_weekly", strPtr("all"), false)
	if err != nil {
		t.Fatalf("empty Get: %v", err)
	}
	stale, _ := empty["stale"].(bool)
	errorText, _ := empty["error"].(string)
	if !stale || !strings.Contains(errorText, "未收到该榜") {
		t.Fatalf("empty chart stale=%v error=%q", stale, errorText)
	}
	if empty["fetched_at"] != first["fetched_at"] || len(chartRows(t, empty)) != 2 {
		t.Fatalf("empty chart items = %v fetched=%v", chartRows(t, empty), empty["fetched_at"])
	}
	timeout, err := cache.Get("javranking_dmm_weekly", strPtr("all"), true)
	if err != nil {
		t.Fatalf("timeout Get: %v", err)
	}
	stale, _ = timeout["stale"].(bool)
	errorText, _ = timeout["error"].(string)
	if !stale || !strings.Contains(errorText, "504") || len(chartRows(t, timeout)) != 2 {
		t.Fatalf("timeout chart = %v", timeout)
	}

	// A restarted process keeps the last successful rows beside the failure.
	restarted := discovery.NewRankingCache(path, nil)
	restarted.Clock = func() float64 { return now }
	restarted.TTL = 0
	restarted.RegisterProvider(newProvider(func(string) (string, error) {
		return "", javError("JavRanking 返回 HTTP 504")
	}))
	staleChart, err := restarted.Get("javranking_dmm_weekly", strPtr("all"), false)
	if err != nil {
		t.Fatalf("restarted Get: %v", err)
	}
	stale, _ = staleChart["stale"].(bool)
	errorText, _ = staleChart["error"].(string)
	if !stale || !strings.Contains(errorText, "504") || len(chartRows(t, staleChart)) != 2 {
		t.Fatalf("restarted chart = %v", staleChart)
	}
}

func TestConcurrentMonthlyReadsFetchTheBoardOnce(t *testing.T) {
	setMonthlyMin(t, 1)
	dir := t.TempDir()
	index := monthIndexMarkdown([]string{"2026-11"})
	body := markdown("dmm-monthly-2026-11", [][4]string{{"1", "MON-001", "First", "11"}}, "榜单")
	var mu sync.Mutex
	counts := map[string]int{}
	fetchMD := func(url string) (string, error) {
		mu.Lock()
		if strings.HasSuffix(url, "index.md") {
			counts["index"]++
			mu.Unlock()
			return index, nil
		}
		counts["month"]++
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		return body, nil
	}
	provider := NewProvider(ProviderConfig{
		FetchMD:     fetchMD,
		FetchDetail: func(string) (string, error) { return "", nil },
		FetchPage:   func(string) (string, error) { return "", nil },
		MonthsPath:  dir + "/months.json",
		MonthsFetch: fetchMD,
		Clock:       func() float64 { return 10000 },
	})
	cachePath := dir + "/rankings-cache.json"
	cache := newTestCache(cachePath, 10000, 60)
	cache.RegisterProvider(provider)
	results := make(chan [][2]string, 6)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chart, err := cache.Get(MonthlySource, strPtr("2026-11"), false)
			if err != nil {
				results <- [][2]string{{"error", err.Error()}}
				return
			}
			rows := make([][2]string, 0)
			items, _ := chart["items"].([]any)
			for _, item := range items {
				row, _ := item.(map[string]any)
				rows = append(rows, [2]string{rowText(row["rank"]), rowText(row["code"])})
			}
			results <- rows
		}()
	}
	wg.Wait()
	close(results)
	seen := 0
	for rows := range results {
		seen++
		if len(rows) != 1 || rows[0] != [2]string{"1", "MON-001"} {
			t.Fatalf("result = %#v", rows)
		}
	}
	if seen != 6 {
		t.Fatalf("results = %d", seen)
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["index"] != 1 || counts["month"] != 1 {
		t.Fatalf("fetch counts = %v", counts)
	}
	stored := storedMap(t, cachePath)
	if _, ok := stored["javranking_dmm_monthly:2026-11"]; !ok {
		t.Fatalf("cache file missing monthly entry: %v", stored)
	}
}

func TestAwardedBoardUsesSiteLevelPagesAndCaches(t *testing.T) {
	setDetailDelay(t, 0)
	dir := t.TempDir()
	ids := idList(100)
	fetcher := &recordingFetcher{fetch: func(url string) (string, error) {
		if strings.HasSuffix(url, ".md") {
			return awardedMarkdown(ids), nil
		}
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		key := parts[len(parts)-1]
		return detailHTML("AAA-"+key, ""), nil
	}}
	provider := NewProvider(ProviderConfig{
		CachePath:   dir + "/javranking-awarded.json",
		FetchMD:     fetcher.call,
		FetchDetail: fetcher.call,
		Sleep:       noSleep,
	})
	cache := newTestCache(dir+"/rankings-cache.json", 10000, 3600)
	cache.RegisterProvider(provider)
	chart, err := cache.Get("javranking_awarded", strPtr("all"), false)
	if err != nil {
		t.Fatalf("Get awarded: %v", err)
	}
	if chart["source_url"] != Site+AwardedSlug+"/" {
		t.Fatalf("source_url = %v", chart["source_url"])
	}
	items, _ := chart["items"].([]any)
	if len(items) != 100 {
		t.Fatalf("items = %d", len(items))
	}
	first, _ := items[0].(map[string]any)
	second, _ := items[1].(map[string]any)
	if first["code"] != "AAA-1" || second["code"] != "AAA-2" {
		t.Fatalf("first items = %v %v", first["code"], second["code"])
	}
	urls := fetcher.snapshot()
	if len(urls) != 101 || urls[0] != Site+AwardedSlug+".md" {
		t.Fatalf("urls = %d first=%q", len(urls), urls[0])
	}
	wantDetail := map[string]bool{}
	for _, key := range ids {
		wantDetail[Site+"videos/"+key+"/"] = true
	}
	for _, url := range urls[1:] {
		if !wantDetail[url] {
			t.Fatalf("unexpected detail url %q", url)
		}
		delete(wantDetail, url)
	}
	if len(wantDetail) != 0 {
		t.Fatalf("missing detail urls: %v", wantDetail)
	}
	awardedFile := storedMap(t, dir+"/javranking-awarded.json")
	if entry, ok := awardedFile["1"].(map[string]any); !ok || entry["code"] != "AAA-1" {
		t.Fatalf("awarded cache = %v", awardedFile["1"])
	}
}
