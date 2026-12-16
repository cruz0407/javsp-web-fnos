package tasks

import (
	"context"
	"strings"
	"testing"
)

func TestDecodeOutputGB18030CP932AndReplaceParity(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"utf8", []byte("plain 中文"), "plain 中文"},
		{"gbk-chinese", []byte{0xd6, 0xd0, 0xce, 0xc4}, "中文"},
		{"gbk-with-newline", []byte{0xd6, 0xd0, 0xce, 0xc4, '\n'}, "中文\n"},
		// Python tries gb18030 before cp932, so this valid GB18030 pair wins.
		{"gb18030-before-cp932", []byte{0x82, 0xa0, 0x82, 0xa2}, "偁偄"},
		// Invalid GB18030 falls through to CP932 single-byte PUA mappings.
		{"cp932-single-pua", []byte{0xff, 0xfe, 0xfd}, "\uf8f3\uf8f2\uf8f1"},
		{"cp932-mixed-ascii", append([]byte("abc"), 0xff), "abc\uf8f3"},
		// Invalid in both converters -> UTF-8 errors=replace (one U+FFFD per byte).
		{"utf8-replace", []byte{0x81, 0x20}, "\ufffd "},
	}
	for _, tc := range cases {
		if got := DecodeOutput(tc.raw); got != tc.want {
			t.Errorf("%s: DecodeOutput(%x)=%q want %q", tc.name, tc.raw, got, tc.want)
		}
	}
	// FoldLine applies decoding plus CR folding/trimming.
	if got := FoldLine(append([]byte{0xd6, 0xd0, 0xce, 0xc4}, []byte("\r最终\r\n")...)); got != "最终" {
		t.Errorf("FoldLine gbk+cr=%q", got)
	}
}

func TestCasefoldFullUnicodeAndSQLiteParity(t *testing.T) {
	cases := map[string]string{
		"ABC":    "abc",
		"Straße": "strasse",
		"ẞ":      "ss",
		"İ":      "i\u0307",
		"中文AbC":  "中文abc",
		"":       "",
		"Grüße":  "grüsse",
		"Ｆｕｌｌ":   "ｆｕｌｌ",
	}
	for input, want := range cases {
		if got := Casefold(input); got != want {
			t.Errorf("Casefold(%q)=%q want %q", input, got, want)
		}
	}
	if got := NormalizePath(`D:\Media\Straße\`); got != "d:/media/strasse" {
		t.Errorf("NormalizePath=%q", got)
	}
	store, temp := openTestStore(t)
	ctx := context.Background()
	var folded string
	if err := store.DB().QueryRowContext(ctx, "SELECT casefold('Straße')").Scan(&folded); err != nil || folded != "strasse" {
		t.Fatalf("sqlite casefold=%q err=%v", folded, err)
	}
	if err := store.DB().QueryRowContext(ctx, "SELECT casefold('İ')").Scan(&folded); err != nil || folded != "i\u0307" {
		t.Fatalf("sqlite casefold dotted I=%q err=%v", folded, err)
	}
	if err := store.DB().QueryRowContext(ctx, "SELECT casefold(NULL)").Scan(&folded); err != nil || folded != "" {
		t.Fatalf("sqlite casefold(NULL)=%q err=%v", folded, err)
	}
	record := storeTestItem(temp, "fold-1", TaskSucceeded, map[string]any{
		"metadata_override": map[string]any{"title": "Straße", "actress": []any{"Straße"}},
	})
	if err := store.Upsert(ctx, record); err != nil {
		t.Fatal(err)
	}
	page, err := store.Page(ctx, TaskFilters{Limit: 10, Query: "STRASSE", Field: "actress"})
	if err != nil {
		t.Fatal(err)
	}
	if anyInt(page["total"]) != 1 {
		t.Fatalf("full Unicode casefold search total=%v", page["total"])
	}
	page, err = store.Page(ctx, TaskFilters{Limit: 10, Query: "straße", Field: "title"})
	if err != nil {
		t.Fatal(err)
	}
	if anyInt(page["total"]) != 1 {
		t.Fatalf("title casefold search total=%v", page["total"])
	}
	// Identity/movie_file_key now use full casefold too.
	if strings.Contains(Identity("Straße-123"), "ß") {
		t.Fatalf("Identity did not casefold: %q", Identity("Straße-123"))
	}
	if MovieFileKey("Straße-CD1.mp4") != "strasse" {
		t.Fatalf("MovieFileKey=%q", MovieFileKey("Straße-CD1.mp4"))
	}
}
