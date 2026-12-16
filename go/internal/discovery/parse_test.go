package discovery

import (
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
