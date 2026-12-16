package httpsrv

import (
	"bytes"
	"strings"
	"testing"
)

// Golden values captured from Python's json.dumps(..., ensure_ascii=False,
// separators=(",", ":")) so Go serialises payloads byte-for-byte like the
// current FastAPI implementation.
func TestOrderedJSONMatchesPythonDumps(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{
			name: "compact no spaces",
			in:   NewOrderedMap().Set("a", 1).Set("b", "x"),
			want: `{"a":1,"b":"x"}`,
		},
		{
			name: "unicode is not escaped",
			in:   NewOrderedMap().Set("detail", "未登录，请稍后重试"),
			want: `{"detail":"未登录，请稍后重试"}`,
		},
		{
			name: "nested order preserved",
			in: NewOrderedMap().Set("items", []any{
				NewOrderedMap().Set("id", "ABC-0001").Set("progress", NewOrderedMap().Set("output", NewOrderedMap().Set("save_dir", "library/ABC-0001"))),
			}).Set("total", 1),
			want: `{"items":[{"id":"ABC-0001","progress":{"output":{"save_dir":"library/ABC-0001"}}}],"total":1}`,
		},
		{
			name: "python float repr keeps .0",
			in:   NewOrderedMap().Set("confidence", 0.7).Set("zero", 0.0).Set("whole", 1.0),
			want: `{"confidence":0.7,"zero":0.0,"whole":1.0}`,
		},
		{
			name: "control chars and quotes",
			in:   NewOrderedMap().Set("text", "a\"b\\c\nd\te\u0001"),
			want: `{"text":"a\"b\\c\nd\te\u0001"}`,
		},
		{
			name: "html characters stay raw",
			in:   NewOrderedMap().Set("html", "<tag>&x</tag>"),
			want: `{"html":"<tag>&x</tag>"}`,
		},
		{
			name: "null and bool",
			in:   NewOrderedMap().Set("manual", nil).Set("ok", true).Set("no", false),
			want: `{"manual":null,"ok":true,"no":false}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DumpJSON(c.in)
			if string(got) != c.want {
				t.Fatalf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestParseOrderedPreservesKeyOrderAndNumbers(t *testing.T) {
	src := `{"z":1,"a":{"b":[1,2.0,"中文",null]},"m":true}`
	v, err := ParseJSON([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := v.(*OrderedMap)
	if !ok {
		t.Fatalf("type %T", v)
	}
	if strings.Join(m.Keys(), ",") != "z,a,m" {
		t.Fatalf("keys %v", m.Keys())
	}
	if got := string(DumpJSON(v)); got != src {
		t.Fatalf("roundtrip\n got %s\nwant %s", got, src)
	}
	// Update keeps the original position, new keys append (CPython dict order).
	m.Set("z", 9)
	m.Set("extra", "x")
	if got := string(DumpJSON(v)); got != `{"z":9,"a":{"b":[1,2.0,"中文",null]},"m":true,"extra":"x"}` {
		t.Fatalf("update order %s", got)
	}
	if _, ok := m.Get("missing"); ok {
		t.Fatal("missing key found")
	}
}

func TestDumpJSONDoesNotEscapeUnicodeLineSeparators(t *testing.T) {
	// Python ensure_ascii=False leaves U+2028 raw; encoding/json escapes it.
	got := DumpJSON(NewOrderedMap().Set("s", "a\u2028b"))
	want := "{\"s\":\"a\u2028b\"}"
	if !bytes.Equal(got, []byte(want)) {
		t.Fatalf("got %q want %q", got, want)
	}
}
