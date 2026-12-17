package sites

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"javsp-go/internal/provider"
)

func TestGoldenMovieInfoRoundTrip(t *testing.T) {
	goldens := [][]string{
		{"prestige", "ABP-647.json"},
		{"fanza", "abc00123.json"},
		{"fanza", "legacyv001.json"},
		{"fanza", "legacyv001-hardworking.json"},
		{"fanza", "legacyd002.json"},
		{"fc2", "FC2-718323.json"},
		{"fc2", "FC2-718323-hardworking.json"},
	}
	for _, parts := range goldens {
		name := strings.Join(parts, "/")
		t.Run(name, func(t *testing.T) {
			raw := []byte(readTestFile(t, parts...))
			var want map[string]any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("decode golden: %v", err)
			}
			movie, err := provider.FromJSON(raw)
			if err != nil {
				t.Fatalf("FromJSON: %v", err)
			}
			got := normalizeJSONMap(t, movie.ToMap())
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("FromJSON/ToMap mismatch\ngot:  %v\nwant: %v", got, want)
			}
			if len(movie.Order()) < 25 {
				t.Fatalf("MovieInfo.Order() = %v", movie.Order())
			}
			ordered, err := movie.MarshalOrderedJSON()
			if err != nil {
				t.Fatalf("MarshalOrderedJSON: %v", err)
			}
			reloaded, err := provider.FromJSON(ordered)
			if err != nil {
				t.Fatalf("FromJSON(ordered): %v", err)
			}
			if !reflect.DeepEqual(normalizeJSONMap(t, reloaded.ToMap()), want) {
				t.Fatalf("ordered JSON round-trip mismatch")
			}

			// Explicit dynamic keys survive an ordered JSON round-trip too.
			movie.MarkDynamic("covers")
			movie.Covers = []string{"https://example.com/cover.jpg"}
			movie.MarkDynamic("big_covers")
			movie.BigCovers = []string{"https://example.com/big.jpg"}
			movie.MarkDynamic("field_sources")
			movie.FieldSources = map[string][]string{"title": {"prestige", "fanza"}}
			withDynamic, err := movie.MarshalOrderedJSON()
			if err != nil {
				t.Fatalf("MarshalOrderedJSON dynamic: %v", err)
			}
			restored, err := provider.FromJSON(withDynamic)
			if err != nil {
				t.Fatalf("FromJSON dynamic: %v", err)
			}
			if !restored.HasDynamic("covers") || !restored.HasDynamic("big_covers") || !restored.HasDynamic("field_sources") {
				t.Fatal("dynamic keys lost in round-trip")
			}
			if !reflect.DeepEqual(restored.Covers, movie.Covers) ||
				!reflect.DeepEqual(restored.BigCovers, movie.BigCovers) ||
				!reflect.DeepEqual(restored.FieldSources, movie.FieldSources) {
				t.Fatalf("dynamic values mismatch: %v", restored.ToMap())
			}
			var orderedKeys []string
			if err := json.Unmarshal(withDynamic, &want); err != nil {
				t.Fatal(err)
			}
			for key := range want {
				orderedKeys = append(orderedKeys, key)
			}
			if len(orderedKeys) != 28 {
				t.Fatalf("round-tripped keys = %d, want 28 (25 base + 3 dynamic): %v", len(orderedKeys), orderedKeys)
			}
		})
	}
}

func normalizeJSONMap(t *testing.T, value map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal map: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	return out
}
