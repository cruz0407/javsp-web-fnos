package javranking

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConstantsMatchPythonModule(t *testing.T) {
	if Site != "https://javranking.cc/zh-hans/" || Base != Site+"rankings/" || IndexURL != Base+"index.md" {
		t.Fatalf("site constants drifted: %q %q %q", Site, Base, IndexURL)
	}
	if AwardedSlug != "most-awarded-videos" || TopCount != 100 || Period != "all" {
		t.Fatalf("board constants drifted")
	}
	if DefaultCron != "20 4 * * 1" {
		t.Fatalf("DefaultCron = %q", DefaultCron)
	}
	if MonthlySource != "javranking_dmm_monthly" || MonthlyList != "dmm_monthly" ||
		MonthlyName != "JavRanking · DMM 月度热销" || MonthlyMin != 80 || MonthsTTL != 3600.0 {
		t.Fatalf("monthly constants drifted")
	}
	if RetiredDetail != "Sakura 插件功能已下线" {
		t.Fatalf("RetiredDetail = %q", RetiredDetail)
	}
	expectedBoards := []struct {
		list, source, slug, name, title string
		min                             int
	}{
		{"dmm_weekly", "javranking_dmm_weekly", "dmm-weekly", "DMM 本周热销", "JavRanking · DMM 本周热销", 70},
		{"weekly_hot", "javranking_weekly_hot", "javranking-hottest-top250-weekly", "JavRanking 本周热播", "JavRanking · 本周热播", 200},
		{"javlibrary", "javranking_javlibrary", "javlibrary-top250", "JavLibrary TOP250", "JavRanking · JavLibrary TOP250", 200},
		{"awarded", "javranking_awarded", "most-awarded-videos", "全站神作总榜 TOP 100", "JavRanking · 神作 TOP100", 100},
	}
	if len(Boards) != len(expectedBoards) {
		t.Fatalf("boards = %d", len(Boards))
	}
	for i, want := range expectedBoards {
		board := Boards[i]
		if board.List != want.list || SourceID(board) != want.source || board.Slug != want.slug ||
			board.Name != want.name || board.Title != want.title || board.MinItems != want.min {
			t.Fatalf("board[%d] = %+v want %+v", i, board, want)
		}
	}
	for _, board := range Boards {
		if BoardBySlug[board.Slug].List != board.List || BoardByID[SourceID(board)].Slug != board.Slug {
			t.Fatalf("board index mismatch for %s", board.List)
		}
	}
	sources := Sources()
	if len(sources) != 4 {
		t.Fatalf("sources = %d", len(sources))
	}
	for i, info := range sources {
		if info["id"] != "javranking_"+Boards[i].List || info["name"] != Boards[i].Title {
			t.Fatalf("source[%d] = %v", i, info)
		}
		periods, _ := info["periods"].([]string)
		if len(periods) != 1 || periods[0] != "all" || info["default_period"] != "all" {
			t.Fatalf("source[%d] periods = %v", i, info)
		}
	}
}

func TestMonthlyHelpersAndBoardURLs(t *testing.T) {
	slug, err := MonthlySlug("2026-11")
	if err != nil || slug != "dmm-monthly-2026-11" {
		t.Fatalf("MonthlySlug = %q %v", slug, err)
	}
	if _, err := MonthlySlug("2026-13"); err == nil || err.Error() != "DMM 月度榜单周期无效" {
		t.Fatalf("invalid MonthlySlug err = %v", err)
	}
	if MonthlyFromSlug("dmm-monthly-2026-11") != "2026-11" || MonthlyFromSlug("dmm-monthly-x") != "" ||
		MonthlyFromSlug(nil) != "" || MonthlyFromSlug("2026-11") != "" {
		t.Fatalf("MonthlyFromSlug mismatch")
	}
	board, err := MonthlyBoard("2026-11")
	if err != nil {
		t.Fatalf("MonthlyBoard: %v", err)
	}
	if board.List != "dmm_monthly" || board.Source != "javranking_dmm_monthly" || board.Slug != "dmm-monthly-2026-11" ||
		board.Name != MonthlyName || board.MinItems != MonthlyMin || SourceID(board) != MonthlySource {
		t.Fatalf("monthly board = %+v", board)
	}
	if _, err := MonthlyBoard("2026-13"); err == nil || err.Error() != "DMM 月度榜单周期无效" {
		t.Fatalf("invalid MonthlyBoard err = %v", err)
	}
	dmm := BoardByID["javranking_dmm_weekly"]
	if BoardURL(dmm) != "https://javranking.cc/zh-hans/rankings/dmm-weekly.md" {
		t.Fatalf("BoardURL dmm = %q", BoardURL(dmm))
	}
	if BoardPageURL(dmm) != "https://javranking.cc/zh-hans/rankings/dmm-weekly/" {
		t.Fatalf("BoardPageURL dmm = %q", BoardPageURL(dmm))
	}
	awarded := BoardByID["javranking_awarded"]
	if BoardURL(awarded) != "https://javranking.cc/zh-hans/most-awarded-videos.md" {
		t.Fatalf("BoardURL awarded = %q", BoardURL(awarded))
	}
	if BoardPageURL(awarded) != "https://javranking.cc/zh-hans/most-awarded-videos/" {
		t.Fatalf("BoardPageURL awarded = %q", BoardPageURL(awarded))
	}
	if BoardPageURL(board) != "https://javranking.cc/zh-hans/rankings/dmm-monthly-2026-11/" {
		t.Fatalf("monthly page url = %q", BoardPageURL(board))
	}
}

func TestBoardMinimumRejectsTruncatedResponse(t *testing.T) {
	board := BoardByID["javranking_dmm_weekly"]
	body := markdown("dmm-weekly", [][4]string{{"1", "ABC-001", "Only", "1"}}, "榜单")
	_, err := FetchBoard(board, func(string) (string, error) { return body, nil }, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "至少 70") || !strings.Contains(err.Error(), "仅抓到 1 个番号") {
		t.Fatalf("FetchBoard err = %v", err)
	}
}

func TestBoardCoversComeFromPublicFilmsJSON(t *testing.T) {
	cover := "https://static.javranking.cc/video/cover/12.webp"
	page := boardPageHTML(map[string]string{"ABC-001": cover, "BAD-002": "https://evil.example/cover.webp"})
	board := BoardByID["javranking_dmm_weekly"]
	body := markdown("dmm-weekly", [][4]string{
		{"1", "ABC-001", "First", "12"}, {"2", "DEF-002", "Second", "13"},
	}, "榜单")
	fetcher := &recordingFetcher{fetch: func(url string) (string, error) {
		if strings.HasSuffix(url, "/") {
			return page, nil
		}
		return body, nil
	}}
	rows, err := FetchBoard(board, fetcher.call, intPtr(2), fetcher.call)
	if err != nil {
		t.Fatalf("FetchBoard: %v", err)
	}
	urls := fetcher.snapshot()
	if len(urls) != 2 || urls[0] != "https://javranking.cc/zh-hans/rankings/dmm-weekly.md" ||
		urls[1] != "https://javranking.cc/zh-hans/rankings/dmm-weekly/" {
		t.Fatalf("requested urls = %v", urls)
	}
	if rows[0]["cover"] != cover || rows[1]["cover"] != "" {
		t.Fatalf("covers = %q %q", rows[0]["cover"], rows[1]["cover"])
	}

	// A blocked cover page must not discard a valid board.
	blocked := func(url string) (string, error) {
		if strings.HasSuffix(url, "/") {
			return "", javError("JavRanking 返回 HTTP 503")
		}
		return body, nil
	}
	rows, err = FetchBoard(board, blocked, intPtr(2), blocked)
	if err != nil {
		t.Fatalf("FetchBoard blocked covers: %v", err)
	}
	if rows[0]["cover"] != "" || rows[1]["cover"] != "" {
		t.Fatalf("blocked covers = %q %q", rows[0]["cover"], rows[1]["cover"])
	}
}

func TestAwardedIDsAndDetailsAreCachedAndOrdered(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	cacheFile := t.TempDir() + "/awarded.json"
	var mu sync.Mutex
	var detailKeys []string
	page := awardedMarkdown(ids)
	mdFetcher := &recordingFetcher{fetch: func(string) (string, error) { return page, nil }}
	detailFetch := func(url string) (string, error) {
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		key := parts[len(parts)-1]
		mu.Lock()
		detailKeys = append(detailKeys, key)
		mu.Unlock()
		return detailHTML("AAA-"+pad3(key), "https://static.javranking.cc/video/cover/"+key+".webp"), nil
	}
	items, err := FetchAwardedItems(mdFetcher.call, detailFetch, cacheFile, nil)
	if err != nil {
		t.Fatalf("FetchAwardedItems: %v", err)
	}
	urls := mdFetcher.snapshot()
	if urls[0] != Site+AwardedSlug+".md" {
		t.Fatalf("awarded markdown url = %q", urls[0])
	}
	if len(items) != 100 {
		t.Fatalf("items = %d", len(items))
	}
	if items[0]["rank"] != 1 || items[0]["code"] != "AAA-001" ||
		items[len(items)-1]["rank"] != 100 || items[len(items)-1]["code"] != "AAA-100" {
		t.Fatalf("first/last items = %v / %v", items[0], items[len(items)-1])
	}
	if items[0]["cover"] != "https://static.javranking.cc/video/cover/1.webp" ||
		items[len(items)-1]["cover"] != "https://static.javranking.cc/video/cover/100.webp" {
		t.Fatalf("covers = %v %v", items[0]["cover"], items[len(items)-1]["cover"])
	}
	if items[0]["source_url"] != Site+"videos/1/" || items[0]["source"] != "javranking_awarded" {
		t.Fatalf("item fields = %v", items[0])
	}
	if len(detailKeys) != 100 {
		t.Fatalf("detail requests = %d", len(detailKeys))
	}

	// Reordering the awarded links uses the cached details without refetching.
	page = awardedMarkdown(append([]string{"100"}, ids[:99]...))
	mu.Lock()
	detailKeys = nil
	mu.Unlock()
	items, err = FetchAwardedItems(mdFetcher.call, detailFetch, cacheFile, nil)
	if err != nil {
		t.Fatalf("second FetchAwardedItems: %v", err)
	}
	if items[0]["code"] != "AAA-100" || items[0]["cover"] != "https://static.javranking.cc/video/cover/100.webp" {
		t.Fatalf("reordered first item = %v", items[0])
	}
	mu.Lock()
	fetchedAgain := len(detailKeys)
	mu.Unlock()
	if fetchedAgain != 0 {
		t.Fatalf("detail requests after cache = %d", fetchedAgain)
	}
}

func TestAwardedLegacyCacheRefetchesCoverOnce(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	cacheFile := t.TempDir() + "/awarded.json"
	legacy := map[string]string{}
	for _, key := range ids {
		legacy[key] = "AAA-" + pad3(key)
	}
	payload, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if err := os.WriteFile(cacheFile, payload, 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	var detailMu sync.Mutex
	var detailKeys []string
	detailFetch := func(url string) (string, error) {
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		key := parts[len(parts)-1]
		detailMu.Lock()
		detailKeys = append(detailKeys, key)
		detailMu.Unlock()
		return detailHTML("AAA-"+pad3(key), "https://static.javranking.cc/video/cover/"+key+".webp"), nil
	}
	items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		detailFetch, cacheFile, nil)
	if err != nil {
		t.Fatalf("FetchAwardedItems: %v", err)
	}
	detailMu.Lock()
	fetched := len(detailKeys)
	detailMu.Unlock()
	if fetched != 100 {
		t.Fatalf("legacy cache fetched %d details", fetched)
	}
	if items[0]["cover"] != "https://static.javranking.cc/video/cover/1.webp" {
		t.Fatalf("legacy cover = %v", items[0]["cover"])
	}
	stored := storedMap(t, cacheFile)
	entry, _ := stored["1"].(map[string]any)
	if entry["code"] != "AAA-001" || entry["cover"] != "https://static.javranking.cc/video/cover/1.webp" {
		t.Fatalf("stored entry = %v", stored["1"])
	}

	// A broken count keeps the previous board.
	_, err = FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids[:99]), nil },
		detailFetch, cacheFile, nil)
	if err == nil || !strings.Contains(err.Error(), "链接数量异常") {
		t.Fatalf("99 links err = %v", err)
	}
}

func TestAwardedDetailWithoutNumberFailsClosed(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	detailFetch := func(url string) (string, error) {
		if strings.TrimRight(url, "/") == Site+"videos/50" {
			return `<p class="video-code"></p>`, nil
		}
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		return detailHTML("AAA-"+parts[len(parts)-1], ""), nil
	}
	_, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		detailFetch, t.TempDir()+"/awarded.json", nil)
	if err == nil || !strings.Contains(err.Error(), "缺少唯一有效番号") {
		t.Fatalf("broken detail err = %v", err)
	}
}

func TestAwardedDuplicateCodesAndInvalidCodesFailClosed(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	dir := t.TempDir()
	writeCache := func(name string, codeFor func(index int, key string) string) string {
		cache := &awardedCache{entries: map[string]awardedEntry{}}
		for i, key := range ids {
			cache.set(key, awardedEntry{Code: codeFor(i, key), Cover: strPtr(""), Title: strPtr("样本标题 " + key)})
		}
		path := dir + "/" + name
		if err := writeAwardedCache(path, cache); err != nil {
			t.Fatalf("writeAwardedCache(%s): %v", name, err)
		}
		return path
	}
	noDetail := func(string) (string, error) {
		t.Fatal("no detail fetch expected with a complete cache")
		return "", nil
	}
	validPath := writeCache("awarded.json", func(_ int, key string) string { return "AAA-" + pad3(key) })
	if _, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		noDetail, validPath, nil); err != nil {
		t.Fatalf("cached FetchAwardedItems: %v", err)
	}

	dupPath := writeCache("awarded-dup.json", func(i int, key string) string {
		if i == 1 {
			return "AAA-001" // duplicates key 1 after normalisation
		}
		return "AAA-" + pad3(key)
	})
	_, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		func(string) (string, error) { return "", nil }, dupPath, nil)
	if err == nil || err.Error() != "神作榜番号有重复，保留旧榜" {
		t.Fatalf("duplicate err = %v", err)
	}

	badPath := writeCache("awarded-bad.json", func(i int, key string) string {
		if i == 0 {
			return "invalid"
		}
		return "AAA-" + pad3(key)
	})
	// _awarded_cache skips entries whose code fails valid_code, so key 1 is
	// refetched once and the stored invalid entry is replaced.
	var refetched []string
	_, err = FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		func(url string) (string, error) {
			refetched = append(refetched, url)
			return detailHTML("AAA-001", "https://static.javranking.cc/video/cover/1.webp"), nil
		}, badPath, nil)
	if err != nil {
		t.Fatalf("refetch invalid code: %v", err)
	}
	if len(refetched) != 1 || refetched[0] != Site+"videos/1/" {
		t.Fatalf("refetched = %v", refetched)
	}
	if entry, _ := storedMap(t, badPath)["1"].(map[string]any); entry["code"] != "AAA-001" {
		t.Fatalf("repaired entry = %v", entry)
	}
}

func TestLatestMonthPrefersCurrentAndHandlesCrossYearAndGaps(t *testing.T) {
	day := func(year int, month time.Month, dayOfMonth int) time.Time {
		return time.Date(year, month, dayOfMonth, 0, 0, 0, 0, time.UTC)
	}
	if got := LatestMonth([]string{"2027-01", "2026-12"}, day(2027, 1, 5)); got != "2027-01" {
		t.Fatalf("cross year latest = %q", got)
	}
	if got := LatestMonth([]string{"2026-12", "2026-11"}, day(2027, 2, 5)); got != "2026-12" {
		t.Fatalf("held latest = %q", got)
	}
	if got := LatestMonth([]string{"2026-10", "2026-08"}, day(2026, 12, 5)); got != "2026-10" {
		t.Fatalf("gap latest = %q", got)
	}
	if got := LatestMonth(nil, day(2026, 12, 5)); got != "" {
		t.Fatalf("empty latest = %q", got)
	}
}

func pad3(text string) string {
	for len(text) < 3 {
		text = "0" + text
	}
	return text
}

func storedMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return out
}
