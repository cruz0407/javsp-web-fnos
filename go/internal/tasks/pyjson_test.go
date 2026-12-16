package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPythonJSONEncodingParity(t *testing.T) {
	obj := OrderedObject{
		{Key: "b", Value: 1},
		{Key: "a", Value: OrderedObject{
			{Key: "y", Value: "中文\u2028<>&"},
			{Key: "x", Value: []any{1, 2}},
		}},
		{Key: "z", Value: "ctrl\b\f\n\r\t\x01\"\\/"},
	}
	compact, err := DumpJSON(obj)
	if err != nil {
		t.Fatal(err)
	}
	wantCompact := "{\"b\":1,\"a\":{\"y\":\"中文\u2028<>&\",\"x\":[1,2]},\"z\":\"ctrl\\b\\f\\n\\r\\t\\u0001\\\"\\\\/\"}"
	if compact != wantCompact {
		t.Fatalf("compact mismatch:\n got=%q\nwant=%q", compact, wantCompact)
	}
	if strings.Contains(compact, `\u2028`) || strings.Contains(compact, `\u003c`) {
		t.Fatalf("unexpected Python-incompatible escaping: %q", compact)
	}
	pretty, err := DumpJSONPretty(obj)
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
	// Regular Go maps are emitted with sorted keys (deterministic canonical order).
	sorted, err := DumpJSON(map[string]any{"b": 2, "a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if sorted != `{"a":1,"b":2}` {
		t.Fatalf("sorted map=%q", sorted)
	}
	// OrderedObject also marshals via encoding/json.
	raw, err := obj.MarshalJSON()
	if err != nil || string(raw) != wantCompact {
		t.Fatalf("MarshalJSON=%q err=%v", raw, err)
	}
	// DataStore pretty writes preserve raw UTF-8 and U+2028 like Python.
	dir := t.TempDir()
	store := NewDataStore(dir)
	if err := store.WriteJSON("u2028.json", map[string]any{"s": "line\u2028sep"}); err != nil {
		t.Fatal(err)
	}
	bytesRaw, err := os.ReadFile(filepath.Join(dir, "u2028.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bytesRaw), "\u2028") || strings.Contains(string(bytesRaw), `\u2028`) {
		t.Fatalf("U+2028 not preserved raw: %q", string(bytesRaw))
	}
}
