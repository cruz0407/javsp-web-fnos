package nfo

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestGenerateMinimalMatchesLxmlBytes(t *testing.T) {
	info := Info{
		DVDID:    "ABC-001",
		NfoTitle: "ABC-001 Minimal Title",
	}
	opts := Options{
		CustomGenresFields: []string{},
		CustomTagsFields:   []string{},
	}
	got, err := Generate(info, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	want := `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>
<movie>
  <title>ABC-001 Minimal Title</title>
  <mpaa>NC-17</mpaa>
  <uniqueid type="num" default="true">ABC-001</uniqueid>
  <country>日本</country>
</movie>
`
	if got != want {
		t.Fatalf("minimal NFO mismatch:\n got=%q\nwant=%q", got, want)
	}
}

func TestGenerateFieldOrderAndNesting(t *testing.T) {
	info := Info{
		DVDID:        "TEST-001",
		CID:          "test00001",
		Plot:         "Plot line one.",
		Score:        "8.50",
		OriTitle:     "Original Title",
		NfoTitle:     "Processed Title",
		OriPlot:      "Original plot text.",
		Duration:     "120",
		Serial:       "Series S",
		Director:     "Director D",
		PublishDate:  "2020-01-02",
		Producer:     "Producer P",
		PreviewVideo: "https://example.invalid/trailer.mp4",
		Actress:      []string{"Actress A", "Actress B"},
		ActressPics:  map[string]string{"Actress A": "https://example.invalid/a.jpg"},
	}
	opts := Options{
		CustomGenresFields: []string{},
		CustomTagsFields:   []string{},
	}
	got, err := Generate(info, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	order := []string{
		"<title>Processed Title</title>",
		"<originaltitle>Original Title</originaltitle>",
		"<rating>8.50</rating>",
		"<plot>Plot line one.</plot>",
		"<originalplot>Original plot text.</originalplot>",
		"<runtime>120</runtime>",
		"<mpaa>NC-17</mpaa>",
		"<uniqueid type=\"num\" default=\"true\">TEST-001</uniqueid>",
		"<uniqueid type=\"cid\">test00001</uniqueid>",
		"<country>日本</country>",
		"<set>\n    <name>Series S</name>\n  </set>",
		"<director>Director D</director>",
		"<premiered>2020-01-02</premiered>",
		"<studio>Producer P</studio>",
		"<trailer>https://example.invalid/trailer.mp4</trailer>",
		"<actor>\n    <name>Actress A</name>\n    <thumb>https://example.invalid/a.jpg</thumb>\n  </actor>",
		"<actor>\n    <name>Actress B</name>\n  </actor>",
	}
	last := -1
	for _, needle := range order {
		idx := strings.Index(got, needle)
		if idx < 0 {
			t.Fatalf("missing %q in output:\n%s", needle, got)
		}
		if idx <= last {
			t.Fatalf("%q out of order in output:\n%s", needle, got)
		}
		last = idx
	}
}

func TestGenerateEscapingMatchesLxml(t *testing.T) {
	title := "A&B<C>D\"E'F\r\nline\ttab"
	plot := "a>b]]><![CDATA[raw]]>"
	info := Info{
		DVDID:       "AT\"TR-014\nX",
		CID:         "cid&<>\"x",
		NfoTitle:    title,
		Plot:        plot,
		Actress:     []string{"N&<>"},
		ActressPics: map[string]string{"N&<>": "https://example.invalid/p.jpg?x=1&y=2\"z\nq"},
	}
	opts := Options{
		CustomGenresFields: []string{},
		CustomTagsFields:   []string{},
	}
	got, err := Generate(info, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	wantTitle := "<title>A&amp;B&lt;C&gt;D\"E'F&#13;\nline\ttab</title>"
	if !strings.Contains(got, wantTitle) {
		t.Fatalf("title escaping mismatch:\n got=%q\nwant contains=%q", got, wantTitle)
	}
	wantPlot := "<plot>a&gt;b]]&gt;&lt;![CDATA[raw]]&gt;</plot>"
	if !strings.Contains(got, wantPlot) {
		t.Fatalf("plot escaping mismatch:\n got=%q\nwant contains=%q", got, wantPlot)
	}
	if strings.Contains(got, "<![CDATA[") {
		t.Fatalf("lxml does not emit CDATA; output unexpectedly contains CDATA:\n%s", got)
	}
	wantDVD := "<uniqueid type=\"num\" default=\"true\">AT\"TR-014\nX</uniqueid>"
	if !strings.Contains(got, wantDVD) {
		t.Fatalf("text escaping mismatch, want %q in:\n%s", wantDVD, got)
	}
	wantCID := `<uniqueid type="cid">cid&amp;&lt;&gt;"x</uniqueid>`
	if !strings.Contains(got, wantCID) {
		t.Fatalf("text escaping mismatch, want %q in:\n%s", wantCID, got)
	}
	wantThumb := "<thumb>https://example.invalid/p.jpg?x=1&amp;y=2\"z\nq</thumb>"
	if !strings.Contains(got, wantThumb) {
		t.Fatalf("text escaping mismatch, want %q in:\n%s", wantThumb, got)
	}
	// nfo.py never writes variable attribute values, so check escapeAttr
	// directly against lxml's attribute serialization rules.
	if attr := escapeAttr("a&<>\"'b\nc\td\re"); attr != "a&amp;&lt;&gt;&quot;'b&#10;c&#9;d&#13;e" {
		t.Fatalf("attr escaping mismatch: %q", attr)
	}
}

func TestGenerateRejectsInvalidXMLChars(t *testing.T) {
	tests := []struct {
		name  string
		info  Info
		field string
	}{
		{"nul plot", Info{Title: String("t"), Plot: "a\x00b"}, "plot"},
		{"vertical tab title", Info{Title: String("a\x0bb")}, "title"},
		{"control 0x1f", Info{Title: String("a\x1fb")}, "title"},
		{"noncharacter FFFE", Info{Title: String("a\ufffeb")}, "title"},
		{"noncharacter FFFF", Info{Title: String("a\uffffb")}, "title"},
		{"invalid utf8", Info{Title: String("a\xffb")}, "title"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Generate(tc.info, Options{})
			if err == nil {
				t.Fatalf("expected error for %s", tc.field)
			}
			if !errors.Is(err, ErrInvalidXML) {
				t.Fatalf("expected ErrInvalidXML, got %v", err)
			}
			if !strings.Contains(err.Error(), "ValueError") {
				t.Fatalf("expected ValueError-compatible error, got %v", err)
			}
		})
	}
	// Control characters are accepted by libxml2 when they are not part of
	// the used field (e.g. title not referenced because nfo_title is set).
	ok, err := Generate(Info{Title: String("bad\x00"), NfoTitle: "Used title"}, Options{CustomGenresFields: []string{}, CustomTagsFields: []string{}})
	if err != nil {
		t.Fatalf("unused invalid title should not be rendered: %v", err)
	}
	if !strings.Contains(ok, "<title>Used title</title>") {
		t.Fatalf("missing title: %s", ok)
	}
}

func TestTitleNilAndEmptySemantics(t *testing.T) {
	opts := Options{CustomGenresFields: []string{}, CustomTagsFields: []string{}}
	_, nilTitleErr := Generate(Info{DVDID: "X-1"}, opts)
	if !errors.Is(nilTitleErr, ErrNilTitle) {
		t.Fatalf("expected ErrNilTitle for nil title, got %v", nilTitleErr)
	}
	if nilTitleErr == nil || !strings.Contains(nilTitleErr.Error(), "TypeError") {
		t.Fatalf("expected TypeError text, got %v", nilTitleErr)
	}
	got, err := Generate(Info{DVDID: "X-2", Title: String("")}, opts)
	if err != nil {
		t.Fatalf("empty title should serialize: %v", err)
	}
	if !strings.Contains(got, "  <title></title>\n") {
		t.Fatalf("empty title element mismatch:\n%s", got)
	}
	got, err = Generate(Info{DVDID: "X-3", NfoTitle: "Fallback wins"}, opts)
	if err != nil {
		t.Fatalf("valid nfo_title with nil title failed: %v", err)
	}
	if !strings.Contains(got, "<title>Fallback wins</title>") {
		t.Fatalf("nfo_title not used: %s", got)
	}
}

func TestGenreAndTagTemplatesDedupAndFormatting(t *testing.T) {
	info := Info{
		DVDID:      "CT-017",
		Title:      String("Custom Templates"),
		Genre:      []string{"A", "B", "A"},
		Score:      "6.00",
		Producer:   "Maker M",
		Actress:    []string{"A1", "A2"},
		Uncensored: false,
	}
	opts := Options{
		CustomGenresFields: []string{"{genre}", "{{literal}}", "{num}", "{genre}"},
		CustomTagsFields:   []string{"{actress}", "{score:>5}", "{producer!r}"},
	}
	got, err := Generate(info, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	wantBlocks := []string{
		"  <genre>A</genre>\n",
		"  <genre>B</genre>\n",
		"  <genre>A,B,A</genre>\n",
		"  <genre>{literal}</genre>\n",
		"  <genre>CT-017</genre>\n",
		"  <tag>A1,A2</tag>\n",
		"  <tag> 6.00</tag>\n",
		"  <tag>'Maker M'</tag>\n",
	}
	for _, want := range wantBlocks {
		if strings.Count(got, want) != 1 {
			t.Fatalf("expected exactly one %q, output:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<genre>C</genre>") {
		t.Fatalf("unexpected genre: %s", got)
	}
}

func TestTemplateMissingKeyAndEscapes(t *testing.T) {
	info := Info{DVDID: "MK-018", Title: String("Missing")}
	_, err := Generate(info, Options{CustomGenresFields: []string{"{nonexistent}"}})
	if !errors.Is(err, ErrMissingTemplateKey) {
		t.Fatalf("expected ErrMissingTemplateKey, got %v", err)
	}
	if !strings.Contains(err.Error(), "KeyError") {
		t.Fatalf("expected KeyError text, got %v", err)
	}
	got, err := Generate(info, Options{
		CustomGenresFields: []string{"{{ok}}", "{num}"},
		CustomTagsFields:   []string{},
	})
	if err != nil {
		t.Fatalf("escaped braces failed: %v", err)
	}
	if !strings.Contains(got, "<genre>{ok}</genre>") || !strings.Contains(got, "<genre>MK-018</genre>") {
		t.Fatalf("escaped brace output:\n%s", got)
	}
	// Raw empty template result still becomes an empty genre/tag element.
	got, err = Generate(info, Options{
		CustomGenresFields: []string{""},
		CustomTagsFields:   []string{""},
	})
	if err != nil {
		t.Fatalf("empty template failed: %v", err)
	}
	if !strings.Contains(got, "<genre></genre>") || !strings.Contains(got, "<tag></tag>") {
		t.Fatalf("empty template output:\n%s", got)
	}
	if _, err := Generate(info, Options{CustomGenresFields: []string{"{bad"}}); err == nil {
		t.Fatalf("expected error for unmatched brace")
	}
}

func TestInfoDictDefaultsAndCensor(t *testing.T) {
	opts := DefaultOptions()
	dict, err := Info{CID: "abc00123"}.InfoDict(opts)
	if err != nil {
		t.Fatalf("InfoDict: %v", err)
	}
	checks := map[string]string{
		"num":       "abc00123",
		"title":     "#未知标题",
		"rawtitle":  "#未知标题",
		"actress":   "#未知女优",
		"score":     "0",
		"censor":    "无码",
		"serial":    "#未知系列",
		"director":  "#未知导演",
		"producer":  "#未知制作商",
		"publisher": "#未知发行商",
		"date":      "0000-00-00",
		"year":      "0000",
		"label":     "---",
		"genre":     "",
	}
	for key, want := range checks {
		if dict[key] != want {
			t.Errorf("dict[%q] = %q, want %q", key, dict[key], want)
		}
	}
	dict, err = Info{
		DVDID:       "ABC-001",
		Title:       String("T"),
		OriTitle:    "Original Title",
		Actress:     []string{"A", "B"},
		Uncensored:  true,
		GenreNorm:   []string{"Norm"},
		Genre:       []string{"Raw"},
		PublishDate: "2020-01-02",
		Score:       "7.50",
	}.InfoDict(opts)
	if err != nil {
		t.Fatalf("InfoDict: %v", err)
	}
	if dict["censor"] != "有码" || dict["year"] != "2020" || dict["label"] != "ABC" || dict["genre"] != "Norm" || dict["rawtitle"] != "Original Title" || dict["actress"] != "A,B" {
		t.Fatalf("unexpected dict: %#v", dict)
	}
	empty := Info{}
	if _, err := empty.InfoDict(Options{CensorOptions: []string{}}); err == nil {
		t.Fatalf("expected censor IndexError with empty censor options")
	}
}

func TestInfoJSONShapeTolerance(t *testing.T) {
	var info Info
	if err := json.Unmarshal([]byte(`{"dvdid":"X","title":null,"genre":""}`), &info); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if info.Title != nil || len(info.Genre) != 0 {
		t.Fatalf("expected nil title and empty genre, got title=%v genre=%v", info.Title, info.Genre)
	}
	info = Info{}
	if err := json.Unmarshal([]byte(`{"title":"","genre":"one","uncensored":null,"actress_pics":{}}`), &info); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if info.Title == nil || *info.Title != "" {
		t.Fatalf("expected explicit empty title pointer, got %v", info.Title)
	}
	if len(info.Genre) != 1 || info.Genre[0] != "one" {
		t.Fatalf("expected single genre, got %v", info.Genre)
	}
	if info.Uncensored {
		t.Fatalf("expected null uncensored to decode false")
	}
}
