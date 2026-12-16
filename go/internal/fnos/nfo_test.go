package fnos

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseNFOFullFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(path, []byte(testNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := ParseNFO(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "测试标题" || meta.OriginalTitle != "TEST TITLE" {
		t.Errorf("title fields = %q / %q", meta.Title, meta.OriginalTitle)
	}
	if meta.Num != "ABC-000" || meta.Plot != "测试简介" || meta.Runtime != 120 {
		t.Errorf("core fields = %+v", meta)
	}
	if meta.Premiered != "2026-01-02" || meta.Studio != "" || meta.MPAA != "" {
		t.Errorf("date/mpaa fields = %+v", meta)
	}
	if !reflect.DeepEqual(meta.Genres, []string{"剧情"}) {
		t.Errorf("genres = %v", meta.Genres)
	}
	if len(meta.Actors) != 1 || meta.Actors[0].Name != "测试演员" || meta.Actors[0].Thumb != "" {
		t.Errorf("actors = %+v", meta.Actors)
	}
	if !meta.IsAdult {
		t.Error("num present must mark is_adult")
	}
}

func TestParseNFORootMovieWrapperAndFallbacks(t *testing.T) {
	dir := t.TempDir()
	content := `<root>
  <movie>
    <title>包装标题</title>
    <outline>大纲简介</outline>
    <releasedate>2025-05-06</releasedate>
    <tag>标签A</tag>
    <tag>标签A</tag>
    <genre>剧情</genre>
    <actor><name>演员甲</name><thumb>http://example/a.jpg</thumb></actor>
    <actor><name></name></actor>
    <uniqueid type="num">XYZ-001</uniqueid>
  </movie>
</root>`
	path := filepath.Join(dir, "wrapped.nfo")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := ParseNFO(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "包装标题" || meta.Plot != "大纲简介" {
		t.Errorf("wrapper parse = %+v", meta)
	}
	if meta.OriginalTitle != "包装标题" {
		t.Errorf("originaltitle fallback = %q", meta.OriginalTitle)
	}
	if meta.Premiered != "2025-05-06" {
		t.Errorf("releasedate fallback = %q", meta.Premiered)
	}
	if !reflect.DeepEqual(meta.Genres, []string{"剧情", "标签A"}) {
		t.Errorf("genre+tag order/dedup = %v", meta.Genres)
	}
	if len(meta.Actors) != 1 || meta.Actors[0].Thumb != "http://example/a.jpg" {
		t.Errorf("actors = %+v", meta.Actors)
	}
	if meta.Num != "XYZ-001" {
		t.Errorf("num = %q", meta.Num)
	}
}

func TestParseNFOYearOnlyAndNotAdult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plain.nfo")
	content := `<movie><title>普通影片</title><year>2024</year><runtime>1.9</runtime></movie>`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := ParseNFO(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Premiered != "2024-01-01" {
		t.Errorf("year fallback = %q, want 2024-01-01", meta.Premiered)
	}
	if meta.Runtime != 1 {
		t.Errorf("runtime float truncation = %d, want 1", meta.Runtime)
	}
	if meta.IsAdult {
		t.Error("no num and no adult genre must not be adult")
	}
	// A genre tag marks adult content without a num.
	path2 := filepath.Join(dir, "uncensored.nfo")
	if err := os.WriteFile(path2, []byte(`<movie><title>x</title><genre>无码</genre></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	meta2, err := ParseNFO(path2)
	if err != nil {
		t.Fatal(err)
	}
	if !meta2.IsAdult {
		t.Error("无码 genre must mark is_adult")
	}
}

func TestParseNFOMalformedReturnsError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.nfo")
	if err := os.WriteFile(path, []byte("<movie><title>unterminated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseNFO(path); err == nil {
		t.Error("malformed NFO must return an error")
	}
	if _, err := ParseNFO(filepath.Join(dir, "missing.nfo")); err == nil {
		t.Error("missing NFO must return an error")
	}
}
