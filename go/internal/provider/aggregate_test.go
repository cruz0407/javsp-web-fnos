package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

type aggregateCase struct {
	Name       string                `json:"name"`
	DVDID      *string               `json:"dvdid"`
	CID        *string               `json:"cid"`
	HardSub    bool                  `json:"hard_sub"`
	Uncensored bool                  `json:"uncensored"`
	Config     map[string]any        `json:"config"`
	Aliases    map[string][]string   `json:"aliases"`
	Artwork    map[string][]string   `json:"artwork"`
	Sources    []aggregateSourceCase `json:"sources"`
	Result     map[string]any        `json:"result"`
	Error      string                `json:"error"`
}

type aggregateSourceCase struct {
	Name string         `json:"name"`
	Info map[string]any `json:"info"`
}

type aggregateArtwork struct {
	cover  []string
	stills []string
}

func (a aggregateArtwork) URLs(kind string) []string {
	if kind == "cover" {
		return a.cover
	}
	return a.stills
}

func TestAggregateMatchesPythonInfoSummaryGolden(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "aggregate_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Cases []aggregateCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Cases) < 8 {
		t.Fatalf("aggregate cases = %d, want >= 8", len(payload.Cases))
	}
	for _, tc := range payload.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			base := &MovieInfo{DVDID: tc.DVDID, CID: tc.CID}
			sources := make([]SourceInfo, 0, len(tc.Sources))
			for _, source := range tc.Sources {
				info, err := FromMap(source.Info)
				if err != nil {
					t.Fatalf("source %s FromMap: %v", source.Name, err)
				}
				sources = append(sources, SourceInfo{Source: source.Name, Info: info})
			}
			cfg := AggregateConfig{
				HardSub:                 tc.HardSub,
				Uncensored:              tc.Uncensored,
				RemoveTrailingActorName: boolFromConfig(tc.Config, "remove_trailing_actor_name"),
				RespectSiteAvid:         boolFromConfig(tc.Config, "respect_site_avid"),
				NormalizeActressName:    boolFromConfig(tc.Config, "normalize_actress_name"),
				UseJavDBCover:           stringFromConfig(tc.Config, "use_javdb_cover", "fallback"),
				RequiredKeys:            stringListFromConfig(tc.Config, "required_keys"),
			}
			aliasNames := make([]string, 0, len(tc.Aliases))
			for fixed := range tc.Aliases {
				aliasNames = append(aliasNames, fixed)
			}
			sort.Strings(aliasNames)
			for _, fixed := range aliasNames {
				cfg.ActressAliases = append(cfg.ActressAliases, ActorAlias{Fixed: fixed, Aliases: tc.Aliases[fixed]})
			}
			var artwork ArtworkResolver
			if tc.Artwork != nil {
				artwork = aggregateArtwork{cover: tc.Artwork["cover"], stills: tc.Artwork["stills"]}
			}
			result, err := Aggregate(base, sources, cfg, artwork)
			if tc.Error != "" {
				if err == nil {
					t.Fatalf("expected error %q, got result %v", tc.Error, result)
				}
				if err.Error() != tc.Error {
					t.Fatalf("error = %q, want %q", err.Error(), tc.Error)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := normalizeJSONValue(t, result.ToMap())
			want := normalizeJSONValue(t, tc.Result)
			if !jsonValueEqual(t, got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				t.Fatalf("aggregate drifted from Python info_summary\ngot:\n%s\nwant:\n%s", gotJSON, wantJSON)
			}
		})
	}
}

func boolFromConfig(config map[string]any, key string) bool {
	value, ok := config[key]
	if !ok {
		return false
	}
	flag, _ := value.(bool)
	return flag
}

func stringFromConfig(config map[string]any, key, fallback string) string {
	value, ok := config[key]
	if !ok || value == nil {
		return fallback
	}
	text, _ := value.(string)
	if text == "" {
		return fallback
	}
	return text
}

func stringListFromConfig(config map[string]any, key string) []string {
	value, ok := config[key]
	if !ok || value == nil {
		return nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func TestRemoveTrailingActorInTitleVectors(t *testing.T) {
	cases := []struct {
		title  string
		actors []string
		want   string
	}{
		{"Title - Actor One", []string{"Actor One"}, "Title"},
		{"Title Actor One", []string{"Actor One"}, "Title"},
		{"Title - Actor One & Actor Two", []string{"Actor One", "Actor Two"}, "Title"},
		{"Title", []string{"Other"}, "Title"},
		{"Title - Actor One", nil, "Title - Actor One"},
		{"A.B - C+D", []string{"C+D"}, "A.B"},
		{"Title  Actor", []string{"Actor"}, "Title"},
	}
	for _, tc := range cases {
		if got := RemoveTrailingActorInTitle(tc.title, tc.actors); got != tc.want {
			t.Errorf("RemoveTrailingActorInTitle(%q, %v) = %q, want %q", tc.title, tc.actors, got, tc.want)
		}
	}
}

func TestAggregateFieldSourcesDeterministicOrder(t *testing.T) {
	sources := []SourceInfo{
		{Source: "first", Info: &MovieInfo{
			Title: StrPtr("T1"), URL: StrPtr("https://first"), Genre: []string{"g"},
			PreviewPics: []string{"https://img.test/1.jpg"},
		}},
		{Source: "second", Info: &MovieInfo{
			Title: StrPtr("T2"), Plot: StrPtr("plot"), Cover: StrPtr("https://second/cover.jpg"),
		}},
	}
	cfg := AggregateConfig{RequiredKeys: []string{"title", "cover"}}
	out, err := Aggregate(&MovieInfo{DVDID: StrPtr("BASE")}, sources, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.FieldSources["title"][0] != "first" || out.FieldSources["cover"][0] != "second" {
		t.Fatalf("field sources = %v", out.FieldSources)
	}
	if !reflect.DeepEqual(out.PreviewPicGroups, []PreviewPicGroup{{Source: "first", URLs: []string{"https://img.test/1.jpg"}}}) {
		t.Fatalf("preview pic groups = %v", out.PreviewPicGroups)
	}
	if out.Covers[0] != "https://second/cover.jpg" || *out.Cover != "https://second/cover.jpg" {
		t.Fatalf("cover aggregation = %v / %v", out.Covers, out.Cover)
	}
}
