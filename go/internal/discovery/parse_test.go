package discovery

import (
	"fmt"
	"strings"
	"testing"
)

func movieCard(code, title, key string) string {
	return `<div class="item"><a class="box" href="/v/` + key + `" title="` + title + `"><div class="cover">` +
		`<img src="https://c0.jdbstatic.com/covers/` + key + `.jpg"></div>` +
		`<div class="video-title"><strong>` + code + `</strong></div></a></div>`
}

func javdbBoard(items ...string) string {
	return `<html><h3 class="main-title">Rankings</h3><div class="movie-list">` + strings.Join(items, "") + `</div></html>`
}

func javlibraryPage(codes []string) string {
	cards := strings.Builder{}
	for _, code := range codes {
		cards.WriteString(`<div class="video" id="` + code + `"><a href="./` + code + `.html">` +
			`<div class="id">` + code + `</div><div class="title">` + code + ` title</div>` +
			`<img src="https://pics.dmm.co.jp/` + code + `.jpg"></a></div>`)
	}
	return `<html><div class="videothumblist"><div class="videos">` + cards.String() + `</div></div></html>`
}

func TestParseJavDB(t *testing.T) {
	content := javdbBoard(
		movieCard("ABC-001", "First", "first"),
		movieCard("abc-001", "Duplicate", "dup"),
		movieCard("xyz-002", "Second", "second"),
	)
	rows, err := ParseJavDB(content, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	first := rows[0]
	if first["code"] != "ABC-001" || first["title"] != "First" || first["rank"] != 1 ||
		first["source_url"] != "https://javdb.com/v/first" ||
		first["cover"] != "https://c0.jdbstatic.com/covers/first.jpg" {
		t.Fatalf("first row = %#v", first)
	}
	if rows[1]["code"] != "XYZ-002" || rows[1]["rank"] != 3 {
		t.Fatalf("second row = %#v", rows[1])
	}
	if _, err := ParseJavDB(`<html><div class="movie-list"></div></html>`, true); err == nil || !strings.Contains(err.Error(), "未返回排行榜页面") {
		t.Fatalf("missing main-title error = %v", err)
	}
	if _, err := ParseJavDB(`<html><div class="movie-list"></div></html>`, false); err == nil || !strings.Contains(err.Error(), "页面结构改变") {
		t.Fatalf("structure error = %v", err)
	}
	empty := `<html><div class="empty-message">empty</div></html>`
	if rows, err := ParseJavDB(empty, false); err != nil || len(rows) != 0 {
		t.Fatalf("empty-message board = %#v, %v", rows, err)
	}
}

func TestParseJavLibrary(t *testing.T) {
	rows := ParseJavLibrary(javlibraryPage([]string{"NEW-001", "NEW-002"}), "javlibrary_top", 25)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["code"] != "NEW-001" || rows[0]["rank"] != 26 || rows[1]["rank"] != 27 {
		t.Fatalf("rank offset broken: %#v", rows)
	}
	if rows[0]["source_url"] != "https://www.f101w.com/cn/NEW-001.html" {
		t.Fatalf("source_url = %v", rows[0]["source_url"])
	}
	if rows[0]["cover"] != "https://pics.dmm.co.jp/NEW-001.jpg" || rows[0]["title"] != "NEW-001 title" {
		t.Fatalf("row = %#v", rows[0])
	}
}

func TestParseMoreHot(t *testing.T) {
	content := `<html>
<div class="thumbnail group"><a href="/en/abc-123" alt="ABC-123"><img data-src="https://cdn.surrit.com/a.jpg" alt="ABC-123"></a>
<div class="text-secondary">Title One</div></div>
<div class="thumbnail"><a href="/en/dup-1" alt="DUP-001"></a></div>
<div class="thumbnail group"><a href="/en/xyz-9" alt="XYZ-009"><img src="https://missav.live/b.jpg"></a>
<div class="truncate">  Title Two  </div></div>
</html>`
	rows := ParseMoreHot(content, "more_hot", 12)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["code"] != "ABC-123" || rows[0]["rank"] != 13 || rows[0]["title"] != "Title One" ||
		rows[0]["cover"] != "https://cdn.surrit.com/a.jpg" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1]["code"] != "XYZ-009" || rows[1]["title"] != "Title Two" || rows[1]["cover"] != "https://missav.live/b.jpg" {
		t.Fatalf("row1 = %#v", rows[1])
	}
}

func TestParseFC2(t *testing.T) {
	content := `<html>
<div class="c-ranklist-110">
  <div class="c-ranklabel-120">1</div>
  <div class="c-ranklist-110_tmb"><a href="/article_search.php?id=1234567"><img src="https://contents.fc2.com/x.jpg"></a></div>
  <a href="/article_search.php?id=1234567">作品标题</a>
</div>
<div class="c-ranklist-110">
  <div class="c-ranklabel-121">2</div>
  <div class="c-ranklist-110_tmb"><a href="/article_search.php?id=7654321"><img src="https://contents.fc2.com/y.jpg"></a></div>
  <a href="/article_search.php?id=7654321">另一个</a>
</div>
<div class="c-ranklist-110"><div class="c-ranklabel-120">x</div></div>
</html>`
	rows, err := ParseFC2(content)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["rank"] != 1 || rows[0]["code"] != "FC2-1234567" || rows[0]["title"] != "作品标题" ||
		rows[0]["cover"] != "https://contents.fc2.com/x.jpg" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1]["code"] != "FC2-7654321" || rows[1]["rank"] != 2 {
		t.Fatalf("row1 = %#v", rows[1])
	}
	if _, err := ParseFC2(`<html></html>`); err == nil || !strings.Contains(err.Error(), "FC2 未返回可识别的作品排行榜") {
		t.Fatalf("empty fc2 error = %v", err)
	}
}

func TestParseRankingPageChallengeAndSelection(t *testing.T) {
	if _, err := ParseRankingPage("javdb", "daily", `<html><title>Just a moment...</title></html>`, 1, false); err == nil || !IsSourceError(err) || sourceErrorOf(err).Code != "challenge" {
		t.Fatalf("challenge page error = %v", err)
	}
	if _, err := ParseRankingPage("unknown", "daily", "<html></html>", 1, false); err == nil || !IsSelectionError(err) {
		t.Fatalf("unknown source error = %v", err)
	}
	if _, err := ParseRankingPage("javdb", "daily", javdbBoard(), 0, false); err == nil || !IsSelectionError(err) {
		t.Fatalf("page 0 error = %v", err)
	}
	if _, err := ParseRankingPage("javdb", "daily", javdbBoard(), 1, false); err == nil || !strings.Contains(err.Error(), "页面结构改变或没有可识别的影片") {
		t.Fatalf("empty board error = %v", err)
	}
}

func TestParseJavDBDOMRobustness(t *testing.T) {
	// Attribute order shuffled, single quotes, nested wrappers, comments and
	// HTML entities must parse like lxml DOM traversal.
	content := `<html><body>
<div class="rankings-wrapper">
  <h3 class="main-title"><span>Rankings</span></h3>
  <div class="movie-list">
    <!-- comment between cards -->
    <section class="item featured">
      <a title='A &amp; B "quoted"' href='/v/abc123' class="box">
        <div class="cover-wrap"><div class="cover"><img alt="x" src="//c0.jdbstatic.com/covers/abc.jpg"></div></div>
        <div class="meta"> 2024-02-03 </div>
        <div class="video-title"><span><strong>
          abc-123
        </strong></span></div>
      </a>
    </section>
    <div class="item">
      <a href="/v/def456" title="Second"><div class="video-title"><strong>DEF-456</strong></div></div>
      <a href="/other" title="Not a video link"><strong>IGNORED-001</strong></a>
    </div>
  </div>
</div>
</body></html>`
	rows, err := ParseJavDB(content, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	first := rows[0]
	if first["code"] != "ABC-123" || first["title"] != `A & B "quoted"` || first["rank"] != 1 ||
		first["source_url"] != "https://javdb.com/v/abc123" ||
		first["cover"] != "https://c0.jdbstatic.com/covers/abc.jpg" ||
		first["released_at"] != "2024-02-03" {
		t.Fatalf("first row = %#v", first)
	}
	// The second item has no cover/meta and only its direct child anchor is used.
	second := rows[1]
	if second["code"] != "DEF-456" || second["rank"] != 2 || second["cover"] != "" || second["released_at"] != "" {
		t.Fatalf("second row = %#v", second)
	}
	// Non-ranked mode does not require the main-title heading.
	if rows, err := ParseJavDB(`<div class="movie-list"><div class="item"><a href="/v/x1" title="X"><div class="video-title"><strong>XYZ-001</strong></div></a></div></div>`, false); err != nil || len(rows) != 1 || rows[0]["rank"] != nil {
		t.Fatalf("non-ranked rows = %#v, %v", rows, err)
	}
}

func TestParseJavLibraryFallbackNestedCards(t *testing.T) {
	content := `<html><body><div class="videothumblist"><div class="row"><div class="video">
		<a href="./ABC-001.html"><div class="id">ABC-001</div><div class="title">First <b>Title</b></div>
		<figure><img data-src="ignored" src="https://pics.dmm.co.jp/ABC-001.jpg"></figure></a>
	</div></div><div class="video"><a href="./ABC-002.html"><div class="id">abc-002</div></a></div></div></body></html>`
	rows := ParseJavLibrary(content, "javlibrary_top", 25)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["code"] != "ABC-001" || rows[0]["rank"] != 26 || rows[0]["title"] != "First Title" ||
		rows[0]["cover"] != "https://pics.dmm.co.jp/ABC-001.jpg" ||
		rows[0]["source_url"] != "https://www.f101w.com/cn/ABC-001.html" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1]["code"] != "ABC-002" || rows[1]["rank"] != 27 || rows[1]["title"] != "ABC-002" {
		t.Fatalf("row1 = %#v", rows[1])
	}
}

func TestParseFC2DOMRobustness(t *testing.T) {
	content := `<html><body>
	<section class="c-ranklist-110 card">
		<div class="c-ranklabel-120"><span> 2 </span></div>
		<div class="c-ranklist-110_tmb"><a href="/article_search.php?id=2222222"><img alt="cover" src="https://contents.fc2.com/2.jpg"></a></div>
		<a href="/article_search.php?id=2222222"><img src="https://contents.fc2.com/thumb.jpg"></a>
		<div class="title"><a href="/article_search.php?id=2222222">  Second &amp; Title </a></div>
	</section>
	<section class="c-ranklist-110 card">
		<div class="c-ranklabel-121">1</div>
		<div class="c-ranklist-110_tmb"><a href="/article_search.php?id=1111111"><img src="https://contents.fc2.com/1.jpg"></a></div>
		<a href="/article_search.php?id=1111111">First</a>
	</section>
	<section class="c-ranklist-110"><div class="c-ranklabel-120">not-a-number</div></section>
	</body></html>`
	rows, err := ParseFC2(content)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["rank"] != 1 || rows[0]["code"] != "FC2-1111111" || rows[0]["title"] != "First" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1]["rank"] != 2 || rows[1]["code"] != "FC2-2222222" || rows[1]["title"] != "Second & Title" ||
		rows[1]["cover"] != "https://contents.fc2.com/2.jpg" {
		t.Fatalf("row1 = %#v", rows[1])
	}
}

func TestParseMoreHotDOMRobustness(t *testing.T) {
	content := `<html><body>
	<article class="group thumbnail">
		<a href="/en/abc-123" alt="ABC-123"><figure><img src="https://missav.live/a.jpg"></figure></a>
		<div class="info"><div class="text-secondary"><span>Title</span> One</div></div>
	</article>
	<article class="thumbnail group">
		<div class="badge"><a href="/en/xyz-009" alt="xyz-009"><img data-src="https://cdn.surrit.com/b.jpg" alt="fallback alt"></a></div>
		<div class="truncate"><b>Title Two</b></div>
	</article>
	<article class="thumbnail"><a href="/en/no-001" alt="NO-001"><img src="https://missav.live/c.jpg"></a></article>
	</body></html>`
	rows := ParseMoreHot(content, "more_hot", 12)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["code"] != "ABC-123" || rows[0]["rank"] != 13 || rows[0]["title"] != "Title One" ||
		rows[0]["cover"] != "https://missav.live/a.jpg" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1]["code"] != "XYZ-009" || rows[1]["rank"] != 14 || rows[1]["title"] != "Title Two" ||
		rows[1]["cover"] != "https://cdn.surrit.com/b.jpg" {
		t.Fatalf("row1 = %#v", rows[1])
	}
}

// javlibraryShellFixture builds a sanitized ~5.6KB JavLibrary navigation/login
// shell (the page that cleared page_problem but had no ranking list markers:
// zero video/videos/videothumblist/id classes). It mirrors the 195 captured
// 5666-byte shell using only synthetic markup and padding.
func javlibraryShellFixture() string {
	head := `<!DOCTYPE html><html><head><title>JavLibrary</title>` +
		`<meta charset="utf-8"><link rel="stylesheet" href="/css/main.css">` +
		`<script>var shellPad = "`
	tail := `";</script></head><body>` +
		`<div class="nav"><a href="/cn/">Home</a><a href="/cn/login">Login</a></div>` +
		`<div class="notice">TT-013</div>` +
		`<div class="content"><p>Loading board.</p></div>` +
		`</body></html>`
	pad := 5666 - len(head) - len(tail)
	if pad < 0 {
		pad = 0
	}
	return head + strings.Repeat("x", pad) + tail
}

// TestParseJavLibraryWanted locks the wanted-board parser on a 40-row
// sanitized fixture and the empty-shell boundary: the same fields as Python
// parse_javlibrary (rank/code/title/source/source_url/cover/released_at), and
// a shell yields not_indexed instead of invented rows.
func TestParseJavLibraryWanted(t *testing.T) {
	codes := make([]string, 40)
	for i := range codes {
		codes[i] = fmt.Sprintf("TST-%03d", i+1)
	}
	page := javlibraryPage(codes)
	rows := ParseJavLibrary(page, "javlibrary_wanted", 0)
	if len(rows) != 40 {
		t.Fatalf("javlibrary_wanted rows = %d, want 40", len(rows))
	}
	wantKeys := map[string]bool{
		"rank": true, "code": true, "title": true, "source": true,
		"source_url": true, "cover": true, "released_at": true,
	}
	for i, row := range rows {
		if len(row) != len(wantKeys) {
			t.Fatalf("row %d fields = %#v", i, row)
		}
		for key := range wantKeys {
			if _, ok := row[key]; !ok {
				t.Fatalf("row %d missing %q: %#v", i, key, row)
			}
		}
	}
	first := rows[0]
	if first["rank"] != 1 || first["code"] != "TST-001" || first["source"] != "javlibrary_wanted" ||
		first["source_url"] != "https://www.f101w.com/cn/TST-001.html" ||
		first["cover"] != "https://pics.dmm.co.jp/TST-001.jpg" || first["released_at"] != "" {
		t.Fatalf("first wanted row = %#v", first)
	}
	last := rows[39]
	if last["rank"] != 40 || last["code"] != "TST-040" || last["source"] != "javlibrary_wanted" {
		t.Fatalf("last wanted row = %#v", last)
	}
	// The top board shares the parser/template and must keep 40 rows too.
	top := ParseJavLibrary(page, "javlibrary_top", 0)
	if len(top) != 40 || top[0]["source"] != "javlibrary_top" {
		t.Fatalf("javlibrary_top rows = %d source=%v", len(top), top[0]["source"])
	}
	// The challenge-cleared shell has no list markers -> not_indexed (never 0-row done).
	shell := javlibraryShellFixture()
	if len(shell) != 5666 {
		t.Fatalf("shell fixture bytes = %d, want 5666", len(shell))
	}
	if rows := ParseJavLibrary(shell, "javlibrary_wanted", 0); len(rows) != 0 {
		t.Fatalf("shell rows = %d, want 0", len(rows))
	}
	if _, err := ParseRankingPage("javlibrary_wanted", "monthly", shell, 1, false); err == nil ||
		sourceErrorOf(err) == nil || sourceErrorOf(err).Code != "not_indexed" {
		t.Fatalf("shell parse error = %v, want not_indexed", err)
	}
}
