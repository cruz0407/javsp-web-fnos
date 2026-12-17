package discovery

import (
	"errors"
	"os"
	"testing"
)

const actorSearchHTML = `<html><body><div id="actors">
<div class="actor-box"><a href="/actors/ABC123"><strong>波多野結衣</strong></a></div>
<div class="actor-box"><a href="/actors/DEF456"><strong>新ありな</strong></a></div>
<div class="actor-box"><a href="/actors/ABC123"><strong>波多野結衣</strong></a></div>
</div></body></html>`

const actorPageHTML = `<html><body>
<h2><span class="actor-section-name">波多野結衣, 酒井愛美</span></h2>
<div class="movie-list"><div class="item"><a href="/v/AbC12" title="作品标题">
<div class="video-title"><strong>ABC-123</strong></div>
<div class="cover"><img src="https://jdbstatic.com/img/abc.jpg"></div>
<div class="meta">2024-01-01</div></a></div></div>
</body></html>`

const searchHTML = `<html><body><h2 class="section-title">搜尋結果</h2>
<div class="movie-list"><div class="item"><a href="/v/XyZ99" title="匹配作品">
<div class="video-title"><strong>ABC-123</strong></div>
<div class="cover"><img src="https://jdbstatic.com/img/m.jpg"></div>
<div class="meta">2024-02-02</div></a></div></div></body></html>`

const detailHTML = `<html><head>
<link rel="canonical" href="https://www.javdatabase.com/movies/abc-123/">
<meta property="og:title" content="ABC-123">
<meta property="og:image" content="https://pics.dmm.co.jp/abc.jpg">
</head><body><h1>详情标题</h1></body></html>`

func TestParseJavDBActors(t *testing.T) {
	items, err := ParseJavDBActors(actorSearchHTML)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("dedupe by id: got %d items %v", len(items), items)
	}
	if items[0]["id"] != "ABC123" || items[0]["name"] != "波多野結衣" || items[0]["url"] != JavDB+"/actors/ABC123" {
		t.Fatalf("item0 = %v", items[0])
	}
}

func TestParseJavDBActorsNoContainer(t *testing.T) {
	if _, err := ParseJavDBActors(`<html><body><p>nothing</p></body></html>`); err == nil {
		t.Fatal("expected error for missing actors container")
	}
	login := `<html><body><form action="/login"></form></body></html>`
	_, err := ParseJavDBActors(login)
	if err == nil || err.Error() != "JavDB 要求登录或浏览器验证，当前无法读取公开演员搜索" {
		t.Fatalf("login form error = %v", err)
	}
}

func TestWebCatalogActorDetail(t *testing.T) {
	c := NewWebCatalog(func(rawURL string) (string, error) {
		return actorPageHTML, nil
	}, "")
	actor, movies, err := c.ActorDetail("ABC123")
	if err != nil {
		t.Fatal(err)
	}
	if actor["name"] != "波多野結衣" {
		t.Fatalf("name split on comma: %v", actor["name"])
	}
	if len(movies) != 1 || movies[0]["code"] != "ABC-123" {
		t.Fatalf("movies = %v", movies)
	}
}

func TestWebCatalogFilmSearchMatch(t *testing.T) {
	c := NewWebCatalog(func(rawURL string) (string, error) { return searchHTML, nil }, "")
	rows, err := c.Film("ABC-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["code"] != "ABC-123" || rows[0]["source"] != "javdb" {
		t.Fatalf("rows = %v", rows)
	}
}

func TestWebCatalogFilmDetailFallback(t *testing.T) {
	calls := 0
	c := NewWebCatalog(func(rawURL string) (string, error) {
		calls++
		if calls == 1 {
			return "", NewSourceError("无法读取 javdb.com（ProxyError）", 0, "offline")
		}
		return detailHTML, nil
	}, "")
	rows, err := c.Film("ABC-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["source"] != "javdatabase" || rows[0]["title"] != "详情标题" {
		t.Fatalf("fallback rows = %v", rows)
	}
	if rows[0]["cover"] != "https://pics.dmm.co.jp/abc.jpg" {
		t.Fatalf("cover = %v", rows[0]["cover"])
	}
}

func TestWebCatalogFilmSearchErrorNoFallback(t *testing.T) {
	searchErr := NewSourceError("JavDB 未返回搜索结果页面", 0, "")
	c := NewWebCatalog(func(rawURL string) (string, error) {
		if calls := rawURL; calls == JavDB+"/search?q=ABC-123&f=all&locale=en" {
			return "", searchErr
		}
		return "", NewSourceError("404", 404, "not_indexed")
	}, "")
	_, err := c.Film("ABC-123")
	if err == nil || err.Error() != searchErr.Error() {
		t.Fatalf("expected search error re-raised, got %v", err)
	}
}

func TestWebCatalogActorsAmbiguousAlias(t *testing.T) {
	dir := t.TempDir()
	alias := dir + "/alias.json"
	if err := writeTestFile(alias, `{"甲":["共享别名"],"乙":["共享别名"]}`); err != nil {
		t.Fatal(err)
	}
	c := NewWebCatalog(func(string) (string, error) { return actorSearchHTML, nil }, alias)
	_, err := c.Actors("共享别名")
	if !errors.Is(err, ErrAmbiguousActor) {
		t.Fatalf("expected ambiguous alias error, got %v", err)
	}
}

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}
