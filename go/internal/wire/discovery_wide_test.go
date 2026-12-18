package wire

import (
	"testing"

	"javsp-go/internal/contracts/pyjson"
)

// TestWideCoverSourceMirrorsPythonDiscovery pins wideCoverSource to the frozen
// discovery.wide_cover_source cases (tests/test_discovery_subscriptions.py):
// only a same-directory DMM/JavLibrary <id>ps.jpg portrait poster derives the
// <id>pl.jpg wide jacket. Every other URL — including FC2 contents-thumbnail2
// covers — must stay empty, because the frontend then keeps the real cover
// instead of fetching a nonexistent _fanart URL (which FC2 answers with its
// 404 placeholder image, turning all ranking cards into placeholders).
func TestWideCoverSourceMirrorsPythonDiscovery(t *testing.T) {
	poster := "https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg"
	wide := "https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg"
	cases := []struct {
		name, in, want string
	}{
		{"portrait poster", poster, wide},
		{"query preserved", poster + "?1750000000", wide + "?1750000000"},
		{"query and fragment", poster + "?1750000000#top", wide + "?1750000000#top"},
		{"case insensitive suffix", "https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459PS.JPG",
			"https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg"},
		{"digital poster", "https://pics.dmm.co.jp/digital/video/snos00017/snos00017ps.jpg",
			"https://pics.dmm.co.jp/digital/video/snos00017/snos00017pl.jpg"},
		{"f101w poster", "https://www.f101w.com/cn/h_068mxgs1459ps.jpg",
			"https://www.f101w.com/cn/h_068mxgs1459pl.jpg"},
		{"already wide", wide, ""},
		{"http rejected", "http://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg", ""},
		{"same name folder rejected", "https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459ps/h_068mxgs1459ps.jpg", ""},
		{"credentials rejected", "https://user:secret@pics.dmm.co.jp/h_068mxgs1459ps.jpg", ""},
		{"generic jpg", "https://c0.jdbstatic.com/covers/first.jpg", ""},
		{"generic webp", "https://static.javranking.cc/video/cover/9.webp", ""},
		{"empty", "", ""},
		// FC2 内容市场日榜 cover/source_fanart regression (Bug B): FC2 thumbnails
		// have no derivable wide sibling. Appending _fanart yields a 404 that the
		// CDN answers with a placeholder image, so every card showed the watermark.
		{"fc2 cover", "https://contents-thumbnail2.fc2.com/w356/storage202000.contents.fc2.com/file/286/28519270/1797564585.58.jpg", ""},
		{"fc2 png cover", "https://contents-thumbnail2.fc2.com/w356/storage202000.contents.fc2.com/file/385/38454154/1796977218.15.png", ""},
		{"fc2 fanart already", "https://contents-thumbnail2.fc2.com/w356/storage202000.contents.fc2.com/file/286/28519270/1797564585.58_fanart.jpg", ""},
	}
	for _, tc := range cases {
		if got := wideCoverSource(tc.in); got != tc.want {
			t.Errorf("%s: wideCoverSource(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestFC2RankingCardsDoNotFabricateSourceFanart drives the wire mark path with
// a real FC2 ranking cover: cover == source_cover (the upstream thumbnail) and
// source_fanart stays empty, so catalogArtwork uses the real cover on both
// stacks instead of a 404 placeholder.
func TestFC2RankingCardsDoNotFabricateSourceFanart(t *testing.T) {
	app := newTestApp(t)
	inv := app.inventory()
	cover := "https://contents-thumbnail2.fc2.com/w356/storage202000.contents.fc2.com/file/286/28519270/1797564585.58.jpg"
	marked := inv.markOrdered(pyjson.NewOrderedMap().Set("code", "FC2-5025035").Set("cover", cover))
	if marked.String("cover") != cover || marked.String("source_cover") != cover {
		t.Fatalf("cover/source_cover = %q/%q", marked.String("cover"), marked.String("source_cover"))
	}
	if got := marked.String("source_fanart"); got != "" {
		t.Fatalf("source_fanart = %q, want empty for an FC2 thumbnail", got)
	}
}