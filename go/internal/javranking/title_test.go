package javranking

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// detailHTMLWithTitle is a neutral synthetic detail page fixture: the
// catalogue number lives in <p class="video-code">, while cover and title come
// from a JSON-LD Movie object.
func detailHTMLWithTitle(code, cover, title string) string {
	movie := map[string]any{"@type": "Movie", "name": title}
	if cover != "" {
		movie["image"] = cover
	}
	payload, _ := json.Marshal(movie)
	return fmt.Sprintf(`<html><body><p class="video-code">%s</p><script type="application/ld+json">%s</script></body></html>`,
		code, string(payload))
}

func TestParseVideoTitleStrategies(t *testing.T) {
	cases := []struct {
		name    string
		content string
		code    string
		want    string
	}{
		{
			name:    "json-ld name",
			content: `<script type="application/ld+json">{"@type":"Movie","name":"Sample Title"}</script>`,
			code:    "SAMPLE-001", want: "Sample Title",
		},
		{
			name:    "json-ld graph name",
			content: `<script type="application/ld+json">{"@graph":[{"@type":"Movie","name":"示例标题"}]}</script>`,
			code:    "SAMPLE-001", want: "示例标题",
		},
		{
			name:    "og title",
			content: `<meta property="og:title" content="Sample OG Title">`,
			code:    "SAMPLE-001", want: "Sample OG Title",
		},
		{
			name:    "twitter title",
			content: `<meta name="twitter:title" content="Sample Twitter Title">`,
			code:    "SAMPLE-001", want: "Sample Twitter Title",
		},
		{
			name:    "title strips site suffix dash",
			content: `<title>Sample Title - JavRanking</title>`,
			code:    "SAMPLE-001", want: "Sample Title",
		},
		{
			name:    "title strips site suffix pipe",
			content: `<title>Sample Title | JavRanking</title>`,
			code:    "SAMPLE-001", want: "Sample Title",
		},
		{
			name:    "h1 with nested tags",
			content: `<h1>Sample <span>H1</span> Title</h1>`,
			code:    "SAMPLE-001", want: "Sample H1 Title",
		},
		{
			name: "priority json-ld over og twitter title h1",
			content: `<meta property="og:title" content="OG"><meta name="twitter:title" content="TW">` +
				`<title>Doc - JavRanking</title><h1>Heading</h1>` +
				`<script type="application/ld+json">{"name":"LD"}</script>`,
			code: "SAMPLE-001", want: "LD",
		},
		{
			name:    "priority og over twitter",
			content: `<meta name="twitter:title" content="TW"><meta property="og:title" content="OG">`,
			code:    "SAMPLE-001", want: "OG",
		},
		{
			name:    "priority twitter over title",
			content: `<title>T</title><meta name="twitter:title" content="TW">`,
			code:    "SAMPLE-001", want: "TW",
		},
		{
			name:    "priority title over h1",
			content: `<h1>H</h1><title>T - JavRanking</title>`,
			code:    "SAMPLE-001", want: "T",
		},
		{
			name:    "entities and whitespace",
			content: "<title>  示例&#160;标题\n &amp;  More  </title>",
			code:    "SAMPLE-001", want: "示例 标题 & More",
		},
		{
			name:    "malformed json-ld falls through",
			content: `<script type="application/ld+json">{bad</script><meta property="og:title" content="Fallback">`,
			code:    "SAMPLE-001", want: "Fallback",
		},
		{
			name:    "non-string json-ld name falls through",
			content: `<script type="application/ld+json">{"name": 42}</script><title>Fallback Title</title>`,
			code:    "SAMPLE-001", want: "Fallback Title",
		},
		{
			name:    "missing title falls back to code",
			content: `<p class="video-code">SAMPLE-001</p>`,
			code:    "SAMPLE-001", want: "SAMPLE-001",
		},
		{
			name:    "title equal to code falls back",
			content: `<title>SAMPLE-001 - JavRanking</title>`,
			code:    "SAMPLE-001", want: "SAMPLE-001",
		},
		{
			name:    "json-ld name equal to code falls to og",
			content: `<script type="application/ld+json">{"name":"sample-001"}</script><meta property="og:title" content="Real Synthetic">`,
			code:    "SAMPLE-001", want: "Real Synthetic",
		},
		{
			name:    "comments and scripts ignored",
			content: `<!-- <title>Comment</title> --><script>var x = "<title>Nope</title>";</script><title>Usable</title>`,
			code:    "SAMPLE-001", want: "Usable",
		},
		{
			name:    "title only site suffix falls back",
			content: `<title>  - JavRanking  </title>`,
			code:    "SAMPLE-001", want: "SAMPLE-001",
		},
		{
			name:    "meta single quotes and uppercase property",
			content: `<meta PROPERTY='og:title' CONTENT='Single Quote Title'>`,
			code:    "SAMPLE-001", want: "Single Quote Title",
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			if got := ParseVideoTitle(item.content, item.code); got != item.want {
				t.Fatalf("ParseVideoTitle = %q want %q", got, item.want)
			}
		})
	}
}

func TestParseVideoTitleCapsLength(t *testing.T) {
	long := strings.Repeat("长", MaxTitleRunes+20)
	got := ParseVideoTitle("<title>"+long+"</title>", "SAMPLE-001")
	if utf8.RuneCountInString(got) != MaxTitleRunes {
		t.Fatalf("runes = %d want %d", utf8.RuneCountInString(got), MaxTitleRunes)
	}
	if got != string([]rune(long)[:MaxTitleRunes]) {
		t.Fatalf("capped title mismatch")
	}
}

func TestParseVideoDetailWithTitleKeepsGoldenSignature(t *testing.T) {
	cover := "https://static.javranking.cc/video/cover/1.webp"
	page := `<html><head><title>Sample Title - JavRanking</title></head><body>` +
		`<p class="video-code">SAMPLE-001</p>` +
		`<script type="application/ld+json">{"@type":"Movie","name":"Sample Title","image":"` + cover + `"}</script>` +
		`</body></html>`

	code, gotCover, err := ParseVideoDetail(page)
	if err != nil {
		t.Fatalf("ParseVideoDetail: %v", err)
	}
	if code != "SAMPLE-001" || gotCover != cover {
		t.Fatalf("ParseVideoDetail = (%q,%q)", code, gotCover)
	}
	if got, err := ParseVideoCode(page); err != nil || got != code {
		t.Fatalf("ParseVideoCode = %q %v", got, err)
	}

	titleCode, titleCover, title, err := ParseVideoDetailWithTitle(page)
	if err != nil {
		t.Fatalf("ParseVideoDetailWithTitle: %v", err)
	}
	if titleCode != code || titleCover != gotCover || title != "Sample Title" {
		t.Fatalf("ParseVideoDetailWithTitle = (%q,%q,%q)", titleCode, titleCover, title)
	}

	if _, _, _, err := ParseVideoDetailWithTitle(`<p class="video-code"></p>`); err == nil ||
		!strings.Contains(err.Error(), "缺少唯一有效番号") {
		t.Fatalf("invalid detail err = %v", err)
	}
}

func TestFetchAwardedItemsUsesParsedTitles(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	cacheFile := filepath.Join(t.TempDir(), "awarded.json")
	var mu sync.Mutex
	var detailKeys []string
	detailFetch := func(url string) (string, error) {
		parts := strings.Split(strings.TrimRight(url, "/"), "/")
		key := parts[len(parts)-1]
		mu.Lock()
		detailKeys = append(detailKeys, key)
		mu.Unlock()
		return detailHTMLWithTitle("SAMPLE-"+pad3(key),
			"https://static.javranking.cc/video/cover/"+key+".webp",
			"示例标题 "+key), nil
	}
	mdFetch := func(string) (string, error) { return awardedMarkdown(ids), nil }

	items, err := FetchAwardedItems(mdFetch, detailFetch, cacheFile, nil)
	if err != nil {
		t.Fatalf("FetchAwardedItems: %v", err)
	}
	if len(items) != 100 {
		t.Fatalf("items = %d", len(items))
	}
	if items[0]["title"] != "示例标题 1" || items[99]["title"] != "示例标题 100" {
		t.Fatalf("titles = %v / %v", items[0]["title"], items[99]["title"])
	}
	if items[0]["code"] != "SAMPLE-001" || items[0]["rank"] != 1 ||
		items[0]["source"] != "javranking_awarded" || items[0]["source_url"] != Site+"videos/1/" {
		t.Fatalf("item fields = %v", items[0])
	}
	stored := storedMap(t, cacheFile)
	entry, _ := stored["1"].(map[string]any)
	if entry["code"] != "SAMPLE-001" || entry["title"] != "示例标题 1" ||
		entry["cover"] != "https://static.javranking.cc/video/cover/1.webp" {
		t.Fatalf("stored entry = %v", entry)
	}

	// A second run is served entirely from cache, titles included.
	mu.Lock()
	detailKeys = nil
	mu.Unlock()
	items, err = FetchAwardedItems(mdFetch, detailFetch, cacheFile, nil)
	if err != nil {
		t.Fatalf("second FetchAwardedItems: %v", err)
	}
	if items[0]["title"] != "示例标题 1" || items[99]["title"] != "示例标题 100" {
		t.Fatalf("cached titles = %v / %v", items[0]["title"], items[99]["title"])
	}
	mu.Lock()
	fetched := len(detailKeys)
	mu.Unlock()
	if fetched != 0 {
		t.Fatalf("detail requests after cache = %d", fetched)
	}
}

func TestAwardedCacheMissingTitleRefetchesDetail(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	dir := t.TempDir()

	t.Run("code and cover object without title", func(t *testing.T) {
		cacheFile := filepath.Join(dir, "awarded-no-title.json")
		legacy := map[string]any{}
		for _, key := range ids {
			legacy[key] = map[string]any{
				"code":  "SAMPLE-" + pad3(key),
				"cover": "https://static.javranking.cc/video/cover/" + key + ".webp",
			}
		}
		payload, err := json.Marshal(legacy)
		if err != nil {
			t.Fatalf("marshal legacy: %v", err)
		}
		if err := os.WriteFile(cacheFile, payload, 0o644); err != nil {
			t.Fatalf("write legacy: %v", err)
		}
		var mu sync.Mutex
		var detailKeys []string
		detailFetch := func(url string) (string, error) {
			parts := strings.Split(strings.TrimRight(url, "/"), "/")
			key := parts[len(parts)-1]
			mu.Lock()
			detailKeys = append(detailKeys, key)
			mu.Unlock()
			return detailHTMLWithTitle("SAMPLE-"+pad3(key),
				"https://static.javranking.cc/video/cover/"+key+".webp",
				"Sample Title "+key), nil
		}
		items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
			detailFetch, cacheFile, nil)
		if err != nil {
			t.Fatalf("FetchAwardedItems: %v", err)
		}
		mu.Lock()
		fetched := len(detailKeys)
		mu.Unlock()
		if fetched != 100 {
			t.Fatalf("legacy title-less cache fetched %d details", fetched)
		}
		if items[0]["title"] != "Sample Title 1" || items[99]["title"] != "Sample Title 100" {
			t.Fatalf("titles = %v / %v", items[0]["title"], items[99]["title"])
		}
		entry, _ := storedMap(t, cacheFile)["1"].(map[string]any)
		if entry["title"] != "Sample Title 1" || entry["cover"] != "https://static.javranking.cc/video/cover/1.webp" {
			t.Fatalf("stored entry = %v", entry)
		}
	})

	t.Run("legacy string cache refetches title", func(t *testing.T) {
		cacheFile := filepath.Join(dir, "awarded-string.json")
		legacy := map[string]string{}
		for _, key := range ids {
			legacy[key] = "SAMPLE-" + pad3(key)
		}
		payload, err := json.Marshal(legacy)
		if err != nil {
			t.Fatalf("marshal legacy: %v", err)
		}
		if err := os.WriteFile(cacheFile, payload, 0o644); err != nil {
			t.Fatalf("write legacy: %v", err)
		}
		items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
			func(url string) (string, error) {
				parts := strings.Split(strings.TrimRight(url, "/"), "/")
				key := parts[len(parts)-1]
				return detailHTMLWithTitle("SAMPLE-"+pad3(key), "", "Sample Title "+key), nil
			}, cacheFile, nil)
		if err != nil {
			t.Fatalf("FetchAwardedItems: %v", err)
		}
		if items[0]["title"] != "Sample Title 1" || items[99]["title"] != "Sample Title 100" {
			t.Fatalf("titles = %v / %v", items[0]["title"], items[99]["title"])
		}
		if _, ok := storedMap(t, cacheFile)["1"].(map[string]any)["title"]; !ok {
			t.Fatalf("stored entry missing title: %v", storedMap(t, cacheFile)["1"])
		}
	})

	t.Run("missing title falls back to code and stays cached", func(t *testing.T) {
		cacheFile := filepath.Join(dir, "awarded-fallback.json")
		legacy := map[string]any{}
		for _, key := range ids {
			legacy[key] = map[string]any{"code": "SAMPLE-" + pad3(key), "cover": ""}
		}
		payload, err := json.Marshal(legacy)
		if err != nil {
			t.Fatalf("marshal legacy: %v", err)
		}
		if err := os.WriteFile(cacheFile, payload, 0o644); err != nil {
			t.Fatalf("write legacy: %v", err)
		}
		detailFetch := func(url string) (string, error) {
			parts := strings.Split(strings.TrimRight(url, "/"), "/")
			key := parts[len(parts)-1]
			return `<p class="video-code">SAMPLE-` + pad3(key) + `</p>`, nil
		}
		items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
			detailFetch, cacheFile, nil)
		if err != nil {
			t.Fatalf("FetchAwardedItems: %v", err)
		}
		if items[0]["title"] != "SAMPLE-001" {
			t.Fatalf("fallback title = %v", items[0]["title"])
		}
		noDetail := func(string) (string, error) {
			t.Fatal("fallback title should be cached on the next run")
			return "", nil
		}
		if _, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
			noDetail, cacheFile, nil); err != nil {
			t.Fatalf("cached fallback title: %v", err)
		}
	})
}

func TestAwardedCacheWriteFailureKeepsTitlesInMemory(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	cachePath := filepath.Join(blocker, "awarded.json")
	items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		func(url string) (string, error) {
			parts := strings.Split(strings.TrimRight(url, "/"), "/")
			key := parts[len(parts)-1]
			return detailHTMLWithTitle("SAMPLE-"+pad3(key), "", "Sample Title "+key), nil
		}, cachePath, nil)
	if err != nil {
		t.Fatalf("FetchAwardedItems: %v", err)
	}
	if items[0]["title"] != "Sample Title 1" || items[99]["title"] != "Sample Title 100" {
		t.Fatalf("in-memory titles = %v / %v", items[0]["title"], items[99]["title"])
	}
	if _, statErr := os.Stat(cachePath); statErr == nil {
		t.Fatalf("cache path unexpectedly created: %s", cachePath)
	}
}

func TestAwardedCacheToleratesUnknownEntryFields(t *testing.T) {
	setDetailDelay(t, 0)
	ids := idList(100)
	cacheFile := filepath.Join(t.TempDir(), "awarded-extra.json")
	cache := map[string]any{}
	for _, key := range ids {
		cache[key] = map[string]any{
			"code":   "SAMPLE-" + pad3(key),
			"cover":  "https://static.javranking.cc/video/cover/" + key + ".webp",
			"title":  "Sample Title " + key,
			"extra":  map[string]any{"kept": true},
			"legacy": "ignored",
		}
	}
	payload, err := json.Marshal(cache)
	if err != nil {
		t.Fatalf("marshal cache: %v", err)
	}
	if err := os.WriteFile(cacheFile, payload, 0o644); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	noDetail := func(string) (string, error) {
		t.Fatal("complete entries with unknown fields must not refetch")
		return "", nil
	}
	items, err := FetchAwardedItems(func(string) (string, error) { return awardedMarkdown(ids), nil },
		noDetail, cacheFile, nil)
	if err != nil {
		t.Fatalf("FetchAwardedItems: %v", err)
	}
	if items[0]["title"] != "Sample Title 1" || items[99]["title"] != "Sample Title 100" {
		t.Fatalf("titles = %v / %v", items[0]["title"], items[99]["title"])
	}
}
