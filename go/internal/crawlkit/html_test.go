package crawlkit

import (
	"bytes"
	"io"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"
)

func TestParseDocumentEUCJPAndUTF8(t *testing.T) {
	source := `<html><head><title>テスト作品</title></head><body><div class="foo video-title bar">日本語タイトル</div></body></html>`
	encoded, err := io.ReadAll(transform.NewReader(bytes.NewBufferString(source), japanese.EUCJP.NewEncoder()))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := ParseDocument(encoded, "euc-jp")
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Find("title").Text(); got != "テスト作品" {
		t.Fatalf("euc-jp title = %q", got)
	}
	doc2, err := ParseDocument([]byte(source), "")
	if err != nil {
		t.Fatal(err)
	}
	if got := doc2.Find("title").Text(); got != "テスト作品" {
		t.Fatalf("utf8 title = %q", got)
	}
	if _, err := DecodeBytes([]byte("abc"), "euc-jp"); err != nil {
		t.Fatalf("euc-jp decode ascii failed: %v", err)
	}
}

func TestClassXPathExactString(t *testing.T) {
	want := "contains(concat(' ', normalize-space(@class), ' '), ' video-title ')"
	if got := ClassXPath("video-title"); got != want {
		t.Fatalf("ClassXPath = %q, want %q", got, want)
	}
	if got := ClassSelector("video-title"); got != ".video-title" {
		t.Fatalf("ClassSelector = %q", got)
	}
}

func TestGoqueryFirstAndClassHelpers(t *testing.T) {
	doc, err := ParseHTML(`<div class="a container"><p class="video-title">First</p><p class="video-title">Second</p><span id="x">Val</span></div>`)
	if err != nil {
		t.Fatal(err)
	}
	first, ok := First(doc.Selection, ".video-title")
	if !ok || first.Text() != "First" {
		t.Fatalf("First = %v, %v", first, ok)
	}
	classFirst, ok := FirstByClass(doc.Selection, "p", "video-title")
	if !ok || classFirst.Text() != "First" {
		t.Fatalf("FirstByClass = %v, %v", classFirst, ok)
	}
	if _, ok := FirstByClass(doc.Selection, "div", "missing"); ok {
		t.Fatal("missing class should return false")
	}
	if got := FirstText(doc.Selection, ".video-title"); got != "First" {
		t.Fatalf("FirstText = %q", got)
	}
	if got := FirstText(doc.Selection, ".missing"); got != "" {
		t.Fatalf("missing FirstText = %q", got)
	}
	if got := Attr(doc.Find("#x"), "id"); got != "x" {
		t.Fatalf("Attr = %q", got)
	}
	if got := SelectionText(doc.Selection, ".missing", "fallback"); got != "fallback" {
		t.Fatalf("SelectionText fallback = %q", got)
	}
}

func TestURLJoinAndMakeLinksAbsolute(t *testing.T) {
	cases := []struct {
		base, ref, want string
	}{
		{"https://site.test/a/b.html", "c.jpg", "https://site.test/a/c.jpg"},
		{"https://site.test/a/b.html", "/img/c.jpg", "https://site.test/img/c.jpg"},
		{"https://site.test/a/b.html", "//cdn.test/c.jpg", "https://cdn.test/c.jpg"},
		{"https://site.test/a/b.html", "https://other.test/x", "https://other.test/x"},
		{"https://site.test/a/b.html", "", "https://site.test/a/b.html"},
	}
	for _, tc := range cases {
		got, err := URLJoin(tc.base, tc.ref)
		if err != nil || got != tc.want {
			t.Errorf("URLJoin(%q,%q) = %q,%v want %q", tc.base, tc.ref, got, err, tc.want)
		}
	}
	doc, err := ParseHTML(`<html><head><base href="https://cdn.test/base/"></head><body><a href="p.html">L</a><img src="/i.jpg"></body></html>`)
	if err != nil {
		t.Fatal(err)
	}
	if err := MakeLinksAbsolute(doc, "https://site.test/page"); err != nil {
		t.Fatal(err)
	}
	href, _ := doc.Find("a").Attr("href")
	src, _ := doc.Find("img").Attr("src")
	if href != "https://cdn.test/base/p.html" || src != "https://cdn.test/i.jpg" {
		t.Fatalf("absolute attrs href=%q src=%q", href, src)
	}
	if got := BaseURL(doc, "https://site.test/page"); got != "https://cdn.test/base/" {
		t.Fatalf("BaseURL = %q", got)
	}
	var nilDoc *goquery.Document
	if BaseURL(nilDoc, "https://site.test/") != "https://site.test/" {
		t.Fatal("nil doc base url")
	}
}
