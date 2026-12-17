package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	var raw map[string]any
	if err := decoder.Decode(&raw); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return raw
}

func normalizeJSONValue(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var normalized any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&normalized); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return normalized
}

func jsonValueEqual(t *testing.T, got, want any) bool {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	return string(gotJSON) == string(wantJSON)
}

func TestGoldenRecaptureManifestAndCounts(t *testing.T) {
	manifest := readJSONMap(t, filepath.Join("testdata", "golden_manifest.json"))
	count, _ := manifest["count"].(json.Number).Int64()
	okCount, _ := manifest["ok"].(json.Number).Int64()
	if count != 81 {
		t.Fatalf("manifest count = %d, want 81 (all legacy fixture pairs attempted)", count)
	}
	goldenFiles, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(goldenFiles)) != okCount {
		t.Fatalf("fresh golden files = %d, manifest ok = %d", len(goldenFiles), okCount)
	}
	if okCount == 0 {
		t.Fatal("live Python recapture produced no fresh golden")
	}
	legacyFiles, err := filepath.Glob(filepath.Join("testdata", "legacy", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyFiles) != 81 {
		t.Fatalf("legacy fixture copies = %d, want 81", len(legacyFiles))
	}
	// Every fresh golden is a current Python str(MovieInfo) document.
	for _, path := range goldenFiles {
		raw := readJSONMap(t, path)
		keys := make([]string, 0, len(raw))
		for key := range raw {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		expected := append([]string(nil), MovieInfoFieldOrder...)
		sort.Strings(expected)
		if !reflect.DeepEqual(keys, expected) {
			t.Fatalf("%s keys = %v, want current Python MovieInfo keys %v", filepath.Base(path), keys, expected)
		}
	}
}

func TestFreshGoldenLoadAndWriteRoundTrip(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no fresh golden files")
	}
	for _, path := range files {
		raw := readJSONMap(t, path)
		info, err := FromJSON(mustReadFile(t, path))
		if err != nil {
			t.Fatalf("%s: FromJSON: %v", filepath.Base(path), err)
		}
		roundTrip := normalizeJSONValue(t, info.ToMap())
		want := normalizeJSONValue(t, raw)
		if !jsonValueEqual(t, roundTrip, want) {
			t.Fatalf("%s: round-trip drifted\ngot:  %v\nwant: %v", filepath.Base(path), roundTrip, want)
		}
		// MarshalOrderedJSON must preserve the same JSON values + Python key order.
		ordered, err := info.MarshalOrderedJSON()
		if err != nil {
			t.Fatalf("%s: MarshalOrderedJSON: %v", filepath.Base(path), err)
		}
		var decoded map[string]any
		decoder := json.NewDecoder(strings.NewReader(string(ordered)))
		decoder.UseNumber()
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatalf("%s: ordered json decode: %v", filepath.Base(path), err)
		}
		if !jsonValueEqual(t, normalizeJSONValue(t, decoded), want) {
			t.Fatalf("%s: MarshalOrderedJSON value drift", filepath.Base(path))
		}
		text := string(ordered)
		lastIndex := -1
		for _, key := range MovieInfoFieldOrder {
			index := strings.Index(text, `"`+key+`"`)
			if index < 0 {
				t.Fatalf("%s: ordered JSON missing key %s", filepath.Base(path), key)
			}
			if index < lastIndex {
				t.Fatalf("%s: key %s out of Python insertion order", filepath.Base(path), key)
			}
			lastIndex = index
		}
	}
}

func TestAll81GoldenLoadAndWriteDontLoseFields(t *testing.T) {
	legacyFiles, err := filepath.Glob(filepath.Join("testdata", "legacy", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyFiles) != 81 {
		t.Fatalf("legacy golden count = %d, want 81", len(legacyFiles))
	}
	freshCount := 0
	for _, legacyPath := range legacyFiles {
		name := filepath.Base(legacyPath)
		freshPath := filepath.Join("testdata", "golden", name)
		selected := legacyPath
		if _, err := os.Stat(freshPath); err == nil {
			selected = freshPath
			freshCount++
		}
		raw := readJSONMap(t, selected)
		info, err := FromJSON(mustReadFile(t, selected))
		if err != nil {
			t.Fatalf("%s: FromJSON: %v", name, err)
		}
		roundTrip := info.ToMap()
		for key, want := range raw {
			if key == "注" {
				// Old vendor fixtures carry a stray non-field annotation key;
				// Python MovieInfo.load ignores unknown keys.
				continue
			}
			got, ok := roundTrip[key]
			if !ok {
				t.Fatalf("%s: round-trip lost key %s", name, key)
			}
			if text, isString := want.(string); isString && text == "" && got == nil {
				// Legacy fixture stored "" instead of null for an empty list field.
				continue
			}
			if !jsonValueEqual(t, normalizeJSONValue(t, got), normalizeJSONValue(t, want)) {
				t.Fatalf("%s: key %s changed: got %v want %v", name, key, got, want)
			}
		}
		// preview_pic_groups is a frozen MovieInfo key even in old fixtures that
		// predate it; Go always emits it (null when absent).
		if _, ok := roundTrip["preview_pic_groups"]; !ok {
			t.Fatalf("%s: missing preview_pic_groups", name)
		}
	}
	if freshCount == 0 {
		t.Fatal("expected recaptured golden files to be used")
	}
}

func TestDynamicKeysRoundTripAndPresence(t *testing.T) {
	source := map[string]any{
		"dvdid": "ABC-001", "cid": nil, "title": "Title",
		"preview_pic_groups": []any{
			map[string]any{"source": "a", "urls": []any{"https://img.test/1.jpg"}},
		},
		"covers":        []any{"https://a.test/c.jpg"},
		"big_covers":    []any{},
		"field_sources": map[string]any{"title": []any{"a"}, "cover": []any{"a"}},
	}
	raw, _ := json.Marshal(source)
	info, err := FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasDynamic("covers") || !info.HasDynamic("big_covers") || !info.HasDynamic("field_sources") {
		t.Fatal("dynamic presence lost")
	}
	roundTrip := info.ToMap()
	for _, key := range []string{"covers", "big_covers", "field_sources", "preview_pic_groups"} {
		if _, ok := roundTrip[key]; !ok {
			t.Fatalf("ToMap missing dynamic key %s", key)
		}
	}
	for key, want := range source {
		got, ok := roundTrip[key]
		if !ok || !jsonValueEqual(t, normalizeJSONValue(t, got), normalizeJSONValue(t, want)) {
			t.Fatalf("dynamic key %s mismatch: got %v want %v", key, got, want)
		}
	}
	// Explicit null dynamic key stays present.
	nullDynamic := map[string]any{"dvdid": "ABC-001", "field_sources": nil, "covers": nil}
	nullRaw, _ := json.Marshal(nullDynamic)
	nullInfo, err := FromJSON(nullRaw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := nullInfo.ToMap()["field_sources"]; !ok {
		t.Fatal("explicit null field_sources was dropped")
	}
	if _, ok := nullInfo.ToMap()["covers"]; !ok {
		t.Fatal("explicit null covers was dropped")
	}
	nullJSON, err := nullInfo.MarshalOrderedJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(nullJSON), `"field_sources": null`) || !strings.Contains(string(nullJSON), `"covers": null`) {
		t.Fatalf("ordered JSON dropped explicit null dynamic keys: %s", nullJSON)
	}
	// A fresh raw crawler MovieInfo emits no dynamic keys.
	fresh := NewMovieInfo("ABC-001")
	freshJSON, err := fresh.MarshalOrderedJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(freshJSON), `"covers"`) || strings.Contains(string(freshJSON), `"field_sources"`) {
		t.Fatalf("fresh MovieInfo unexpectedly emitted dynamic keys: %s", freshJSON)
	}
}

func TestStandardJSONUnmarshalPreservesDynamicKeys(t *testing.T) {
	raw := []byte(`{"dvdid":"ABC-001","covers":null,"big_covers":["https://b.test/c.jpg"],"field_sources":{"title":["a"]},"preview_pic_groups":null}`)
	var info MovieInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	m := info.ToMap()
	for _, key := range []string{"covers", "big_covers", "field_sources", "preview_pic_groups"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("json.Unmarshal dropped dynamic key %s", key)
		}
	}
	if !info.HasDynamic("covers") {
		t.Fatal("explicit null covers presence lost via UnmarshalJSON")
	}
	out, err := info.MarshalOrderedJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"covers": null`) || !strings.Contains(string(out), `"field_sources"`) {
		t.Fatalf("re-marshal lost dynamic keys: %s", out)
	}
}

func TestDeepCopyAndEffectiveID(t *testing.T) {
	info := NewMovieInfoByCID("abc001")
	info.Title = StrPtr("原始")
	info.Genre = []string{"g1"}
	info.ActressPics = map[string]string{"a": "u"}
	info.PreviewPicGroups = []PreviewPicGroup{{Source: "s", URLs: []string{"u1"}}}
	info.MarkDynamic("covers")
	clone := info.DeepCopy()
	clone.Title = StrPtr("改")
	clone.Genre[0] = "g2"
	clone.ActressPics["a"] = "changed"
	clone.PreviewPicGroups[0].URLs[0] = "u2"
	if info.GetTitle() != "原始" || info.Genre[0] != "g1" || info.ActressPics["a"] != "u" ||
		info.PreviewPicGroups[0].URLs[0] != "u1" {
		t.Fatal("DeepCopy aliases source state")
	}
	if info.EffectiveID() != "abc001" {
		t.Fatalf("EffectiveID = %q", info.EffectiveID())
	}
	if !clone.HasDynamic("covers") {
		t.Fatal("DeepCopy lost dynamic presence")
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
