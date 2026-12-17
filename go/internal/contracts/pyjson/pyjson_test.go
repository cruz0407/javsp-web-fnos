package pyjson

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

// Golden bytes captured from CPython 3.12:
//
//	json.dumps(value, ensure_ascii=False, separators=(",", ":"))
//
// so every workstream that serialises through this package matches the Python
// implementation byte-for-byte.
func TestCompactMatchesPythonDumps(t *testing.T) {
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
		{
			name: "U+2028/U+2029 stay raw",
			in:   NewOrderedMap().Set("u2028", "a\u2028b").Set("u2029", "c\u2029d"),
			want: "{\"u2028\":\"a\u2028b\",\"u2029\":\"c\u2029d\"}",
		},
		{
			name: "python float notation edges",
			in:   []any{1e-5, 1e16, 1767225600.0, 0.0001, 1234567890123456.0, math.Copysign(0, -1), 1e300, 2.5e-10},
			want: `[1e-05,1e+16,1767225600.0,0.0001,1234567890123456.0,-0.0,1e+300,2.5e-10]`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := string(Dump(c.in))
			if got != c.want {
				t.Fatalf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// Golden rows were produced by CPython json.dumps(value) for every float in
// the table (repr parity). The notation switch (fixed point for -4 <= exp < 16,
// two-digit signed exponents, trailing ".0") must match exactly.
func TestFormatFloatMatchesPythonRepr(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0.0, "0.0"},
		{1.0, "1.0"},
		{0.7, "0.7"},
		{1e-5, "1e-05"},
		{1e-7, "1e-07"},
		{1e-4, "0.0001"},
		{1.5e-7, "1.5e-07"},
		{1e15, "1000000000000000.0"},
		{1e16, "1e+16"},
		{1e17, "1e+17"},
		{1e20, "1e+20"},
		{1e21, "1e+21"},
		{1e22, "1e+22"},
		{123456789012345.0, "123456789012345.0"},
		{1234567890123456.0, "1234567890123456.0"},
		{1767225600.0, "1767225600.0"},
		{0.000001, "1e-06"},
		{0.0000001, "1e-07"},
		{123.456, "123.456"},
		{math.Copysign(0, -1), "-0.0"},
		{1e-300, "1e-300"},
		{1e300, "1e+300"},
		{2.5e-10, "2.5e-10"},
		{1234.5, "1234.5"},
		{100.0, "100.0"},
		{math.NaN(), "NaN"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
	}
	for _, c := range cases {
		if got := FormatFloat(c.in); got != c.want {
			t.Errorf("FormatFloat(%v) = %q, want %q", c.in, got, c.want)
		}
	}
	// 0.1+0.2 is computed at runtime so Go does not fold the decimal literals
	// exactly (CPython: 0.30000000000000004).
	a, b := 0.1, 0.2
	if got := FormatFloat(a + b); got != "0.30000000000000004" {
		t.Errorf("FormatFloat(0.1+0.2) = %q", got)
	}
}

func TestPrettyMatchesPythonIndent2(t *testing.T) {
	obj := OrderedObject{
		{Key: "b", Value: 1},
		{Key: "a", Value: OrderedObject{
			{Key: "y", Value: "中文\u2028<>&"},
			{Key: "x", Value: []any{1, 2}},
		}},
		{Key: "z", Value: "ctrl\b\f\n\r\t\x01\"\\/"},
	}
	wantCompact := "{\"b\":1,\"a\":{\"y\":\"中文\u2028<>&\",\"x\":[1,2]},\"z\":\"ctrl\\b\\f\\n\\r\\t\\u0001\\\"\\\\/\"}"
	compact, err := EncodeString(obj)
	if err != nil {
		t.Fatal(err)
	}
	if compact != wantCompact {
		t.Fatalf("compact mismatch:\n got=%q\nwant=%q", compact, wantCompact)
	}
	pretty, err := EncodePrettyString(obj)
	if err != nil {
		t.Fatal(err)
	}
	wantPretty := "{\n" +
		"  \"b\": 1,\n" +
		"  \"a\": {\n" +
		"    \"y\": \"中文\u2028<>&\",\n" +
		"    \"x\": [\n" +
		"      1,\n" +
		"      2\n" +
		"    ]\n" +
		"  },\n" +
		"  \"z\": \"ctrl\\b\\f\\n\\r\\t\\u0001\\\"\\\\/\"\n" +
		"}"
	if pretty != wantPretty {
		t.Fatalf("pretty mismatch:\n got=%q\nwant=%q", pretty, wantPretty)
	}
	raw, err := obj.MarshalJSON()
	if err != nil || string(raw) != wantCompact {
		t.Fatalf("MarshalJSON=%q err=%v", raw, err)
	}
}

func TestDumpMapSortedAndRoundTrip(t *testing.T) {
	// Regular Go maps are emitted with sorted keys (deterministic canonical order).
	if got := string(Dump(map[string]any{"b": 2, "a": 1})); got != `{"a":1,"b":2}` {
		t.Fatalf("sorted map=%q", got)
	}
	src := `{"z":1,"a":{"b":[1,2.0,"中文",null]},"m":true}`
	v, err := ParseJSON([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := v.(*OrderedMap)
	if !ok {
		t.Fatalf("type %T", v)
	}
	if strings.Join(obj.Keys(), ",") != "z,a,m" {
		t.Fatalf("keys %v", obj.Keys())
	}
	if got := string(Dump(v)); got != src {
		t.Fatalf("roundtrip\n got %s\nwant %s", got, src)
	}
	// Update keeps the original position, new keys append (CPython dict order).
	obj.Set("z", 9).Set("extra", "x")
	if got := string(Dump(v)); got != `{"z":9,"a":{"b":[1,2.0,"中文",null]},"m":true,"extra":"x"}` {
		t.Fatalf("update order %s", got)
	}
	if _, ok := obj.Get("missing"); ok {
		t.Fatal("missing key found")
	}
	// Reject trailing content like json.loads.
	if _, err := ParseJSON([]byte(`{"a":1} {"b":2}`)); err == nil {
		t.Fatal("trailing content accepted")
	}
}

func TestDumpJSONDoesNotEscapeUnicodeLineSeparators(t *testing.T) {
	// Python ensure_ascii=False leaves U+2028 raw; encoding/json escapes it.
	got := Dump(NewOrderedMap().Set("s", "a\u2028b"))
	want := "{\"s\":\"a\u2028b\"}"
	if !bytes.Equal(got, []byte(want)) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestStructAndEmbeddedFieldEncoding(t *testing.T) {
	type inner struct {
		Alpha string `json:"alpha"`
		Skip  string `json:"-"`
		Empty string `json:"empty,omitempty"`
	}
	type outer struct {
		inner
		Name  string  `json:"name"`
		Count int     `json:"count"`
		Ratio float64 `json:"ratio"`
		Tags  []string
		Nil   *int
	}
	got, err := EncodeString(outer{
		inner: inner{Alpha: "中", Skip: "x"},
		Name:  "n",
		Count: 3,
		Ratio: 1.0,
		Tags:  []string{"t1", "t2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"alpha":"中","name":"n","count":3,"ratio":1.0,"Tags":["t1","t2"],"Nil":null}`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRawJSONNumberAndTruthy(t *testing.T) {
	obj := NewOrderedMap().
		Set("raw", RawJSON(`{"k":[1,2]}`)).
		Set("num", Number("2.0")).
		Set("big", int64(9007199254740993))
	if got := string(Dump(obj)); got != `{"raw":{"k":[1,2]},"num":2.0,"big":9007199254740993}` {
		t.Fatalf("dump=%s", got)
	}
	if _, err := Encode(NewOrderedMap().Set("bad", Number("abc"))); err == nil {
		t.Fatal("invalid Number accepted")
	}
	checks := []struct {
		in   any
		want bool
	}{
		{nil, false},
		{false, false},
		{"", false},
		{"x", true},
		{0, false},
		{2, true},
		{0.0, false},
		{Number("0"), false},
		{Number("1.5"), true},
		{[]any{}, false},
		{[]any{1}, true},
		{NewOrderedMap(), false},
		{NewOrderedMap().Set("a", 1), true},
	}
	for i, c := range checks {
		if got := Truthy(c.in); got != c.want {
			t.Errorf("case %d Truthy(%v) = %v want %v", i, c.in, got, c.want)
		}
	}
}

func TestOrderedMapHelpers(t *testing.T) {
	m := NewOrderedMap().Set("a", 1).Set("b", 2).Set("c", 3)
	m.SetDefault("b", 9).SetDefault("d", 4)
	if v, _ := m.Get("b"); v != 2 {
		t.Fatalf("SetDefault overwrote b: %v", v)
	}
	m.Delete("b")
	if strings.Join(m.Keys(), ",") != "a,c,d" || m.Len() != 3 {
		t.Fatalf("after delete keys=%v len=%d", m.Keys(), m.Len())
	}
	nested := NewOrderedMap().Set("obj", NewOrderedMap().Set("k", "v")).Set("list", []any{1, 2}).Set("s", 5)
	if nested.Map("obj").String("k") != "v" {
		t.Fatalf("Map/String failed: %v", nested.Map("obj"))
	}
	if len(nested.List("list")) != 2 {
		t.Fatalf("List failed")
	}
	if nested.String("s") != "5" {
		t.Fatalf("String(int)=%q", nested.String("s"))
	}
	clone := nested.Clone()
	clone.Set("extra", true)
	if nested.Has("extra") {
		t.Fatal("Clone shares keys")
	}
	// ConvertToOrdered sorts Go map keys and converts numbers/lists deeply.
	converted := ConvertToOrdered(map[string]any{"b": []any{map[string]any{"z": 1, "a": 2}}, "a": 1.5})
	if got := string(Dump(converted)); got != `{"a":1.5,"b":[{"a":2,"z":1}]}` {
		t.Fatalf("converted=%s", got)
	}
}

func TestParseJSONFastParserSemantics(t *testing.T) {
	// Strings with escapes, surrogate pairs, empty containers, whitespace and
	// duplicate keys (CPython keeps the first position and last value).
	src := ` { "z" : "a\nb\t\"c\"\\\/\u4e2d\uD83D\uDE00" , "dup" : 1 , "dup" : 2 ,
		"empty_obj" : {} , "empty_arr" : [] , "n" : -12.5e-3 , "ok" : true , "nil" : null } `
	v, err := ParseJSONString(src)
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := v.(*OrderedMap)
	if !ok {
		t.Fatalf("type %T", v)
	}
	wantOrder := "z,dup,empty_obj,empty_arr,n,ok,nil"
	if got := strings.Join(obj.Keys(), ","); got != wantOrder {
		t.Fatalf("keys %v want %s", obj.Keys(), wantOrder)
	}
	if got := obj.String("z"); got != "a\nb\t\"c\"\\/中😀" {
		t.Fatalf("decoded string %q", got)
	}
	if got := obj.String("dup"); got != "2" {
		t.Fatalf("duplicate key value %q", got)
	}
	if got := obj.String("n"); got != "-12.5e-3" {
		t.Fatalf("number literal %q", got)
	}
	if !obj.Map("empty_obj").Has("missing") && obj.Map("empty_obj").Len() != 0 {
		t.Fatal("empty object shape")
	}
	if list := obj.List("empty_arr"); list == nil || len(list) != 0 {
		t.Fatal("empty array must be a non-nil empty list")
	}
	// ParseJSON copies strings so mutating the caller buffer is safe.
	buf := []byte(`{"k":"value"}`)
	parsed, err := ParseJSON(buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range buf {
		buf[i] = 'x'
	}
	if got := parsed.(*OrderedMap).String("k"); got != "value" {
		t.Fatalf("ParseJSON aliased input buffer: %q", got)
	}
	// ParseJSONString may share the input string; its content must round-trip.
	text := `{"k":"value"}`
	parsed, err = ParseJSONString(text)
	if err != nil || DumpString(parsed) != text {
		t.Fatalf("ParseJSONString roundtrip %q err=%v", DumpString(parsed), err)
	}
}

func TestParseJSONRejectsMalformedInput(t *testing.T) {
	bad := []string{
		"", " ", "{", "[", `{"a":}`, `{"a":1,}`, `[1,]`, `{"a" 1}`, `"unterminated`,
		`{"a":01}`, `{"a":+1}`, `{"a":NaN}`, `{"a":"\x"}`, `{"a":"\u12"}`,
		"{\"a\":\"raw\ncontrol\"}", `{"a":1} trailing`, `tru`, `{"a":1}{"b":2}`,
	}
	for _, input := range bad {
		if _, err := ParseJSON([]byte(input)); err == nil {
			t.Errorf("ParseJSON(%q) accepted invalid input", input)
		}
	}
}
