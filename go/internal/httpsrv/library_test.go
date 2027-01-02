package httpsrv

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fixtureSources reproduces the synthetic catalog used to capture Python golden
// payloads (tests/test_library_overview_cache.Fixture, fixed forward-slash paths
// and no media roots so no os.stat happens).
type fixtureSources struct {
	items    []*OrderedMap
	revision int
	movies   []*OrderedMap
	errors   []string
	mappings []PathMapping
	libs     []Library
}

func (f *fixtureSources) Catalog() ([]*OrderedMap, error) { return f.items, nil }
func (f *fixtureSources) DeleteCatalogEntries(ids []string) int {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	filtered := f.items[:0]
	for _, item := range f.items {
		if !set[item.String("id")] {
			filtered = append(filtered, item)
		}
	}
	f.items = filtered
	f.revision++
	return len(ids)
}
func (f *fixtureSources) CatalogRevision() string { return fmt.Sprintf("fixture:%d", f.revision) }
func (f *fixtureSources) CatalogMetrics() *OrderedMap {
	return NewOrderedMap().Set("total", len(f.items))
}
func (f *fixtureSources) MediaCatalog() ([]*OrderedMap, []string) { return f.movies, f.errors }
func (f *fixtureSources) MediaRevision() string                   { return fmt.Sprintf("%d", f.revision) }
func (f *fixtureSources) ListPathMappings() []PathMapping         { return f.mappings }
func (f *fixtureSources) Libraries() []Library                    { return f.libs }
func (f *fixtureSources) Stat(string) error                       { return os.ErrNotExist }

func fixtureFilm(index int) *OrderedMap {
	number := fmt.Sprintf("ABC-%04d", index)
	video := "library/" + number + ".mp4"
	actress := make([]any, 0, 1)
	actress = append(actress, fmt.Sprintf("Actress %02d", index%7))
	metadata := NewOrderedMap().
		Set("dvdid", number).
		Set("title", "Fixture film "+number).
		Set("actress", actress).
		Set("producer", fmt.Sprintf("Studio %02d", index%3)).
		Set("publish_date", fmt.Sprintf("2025-%02d-15", index%12+1)).
		Set("series", fmt.Sprintf("PRD-%03d", index%11))
	progress := NewOrderedMap().
		Set("output", NewOrderedMap().Set("save_dir", "library/"+number)).
		Set("metadata", metadata)
	return NewOrderedMap().
		Set("id", number).
		Set("task_type", "scrape").
		Set("status", "succeeded").
		Set("created_at", fmt.Sprintf("2026-01-%02dT10:00:00+08:00", index%28+1)).
		Set("finished_at", fmt.Sprintf("2026-01-%02dT10:05:00+08:00", index%28+1)).
		Set("updated_at", fmt.Sprintf("2026-02-%02dT11:00:00+08:00", index%27+1)).
		Set("input_directory", video).
		Set("file_name", number+".mp4").
		Set("size_bytes", 1024).
		Set("cover_count", 0).
		Set("_video_paths", []any{video}).
		Set("_original_paths", []any{}).
		Set("library_keys", []any{}).
		Set("progress", progress)
}

func fixtureRemoteMerged() *OrderedMap {
	return NewOrderedMap().
		Set("id", "media-match0001").
		Set("name", "Remote Film").
		Set("title", "Remote Film").
		Set("file_name", "ABC-0005.mp4").
		Set("input_directory", "library/ABC-0005.mp4").
		Set("status", "succeeded").
		Set("source", "media").
		Set("task_type", "media").
		Set("created_at", "2026-01-01T00:00:00+00:00").
		Set("added_at", "2026-01-01T00:00:00+00:00").
		Set("updated_at", "2026-01-02T00:00:00+00:00").
		Set("preset_name", "Cinema · Movies").
		Set("cover_count", 1).
		Set("fanart_count", 0).
		Set("log_entries", []any{}).
		Set("log_tail", []any{}).
		Set("media_reference", NewOrderedMap().
			Set("server_id", "srv1").Set("library_id", "lib1").Set("item_id", "101")).
		Set("library_keys", []any{"srv1:lib1"}).
		Set("progress", NewOrderedMap().
			Set("metadata", NewOrderedMap().
				Set("dvdid", "ABC-0005").Set("title", "Remote Film").Set("plot", "").
				Set("actress", []any{}).Set("director", "").Set("producer", "").
				Set("publisher", "").Set("series", "").Set("publish_date", "2025-01-01")).
			Set("output", NewOrderedMap().Set("save_dir", "library")).
			Set("images", NewOrderedMap()))
}

func fixtureRemoteOnly() *OrderedMap {
	return NewOrderedMap().
		Set("id", "media-only0002").
		Set("name", "Remote Only").
		Set("title", "Remote Only").
		Set("file_name", "REMOTE-0001.mp4").
		Set("input_directory", "library/REMOTE-0001.mp4").
		Set("status", "succeeded").
		Set("source", "media").
		Set("task_type", "media").
		Set("created_at", "2026-01-01T00:00:00+00:00").
		Set("added_at", "2026-01-01T00:00:00+00:00").
		Set("updated_at", "2026-01-02T00:00:00+00:00").
		Set("preset_name", "Cinema · Movies").
		Set("cover_count", 1).
		Set("fanart_count", 0).
		Set("log_entries", []any{}).
		Set("log_tail", []any{}).
		Set("media_reference", NewOrderedMap().
			Set("server_id", "srv1").Set("library_id", "lib1").Set("item_id", "102")).
		Set("library_keys", []any{"srv1:lib1"}).
		Set("progress", NewOrderedMap().
			Set("metadata", NewOrderedMap().
				Set("dvdid", "REMOTE-0001").Set("title", "Remote Only").Set("plot", "").
				Set("actress", []any{}).Set("director", "").Set("producer", "").
				Set("publisher", "").Set("series", "").Set("publish_date", "2025-02-01")).
			Set("output", NewOrderedMap().Set("save_dir", "library")).
			Set("images", NewOrderedMap()))
}

type goldenCase struct {
	Name    string `json:"name"`
	ETag    string `json:"etag"`
	Payload string `json:"payload"`
}

type goldenFile struct {
	Cases []goldenCase `json:"cases"`
}

func loadGolden(t *testing.T) map[string]goldenCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "overview_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file goldenFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	out := map[string]goldenCase{}
	for _, c := range file.Cases {
		out[c.Name] = c
	}
	return out
}

func newLibraryFixtureServer(t *testing.T) (*Server, *fixtureSources, *MemoryCollection) {
	t.Helper()
	sources := &fixtureSources{}
	for i := 0; i < 12; i++ {
		sources.items = append(sources.items, fixtureFilm(i))
	}
	sources.libs = []Library{{Key: "bench:movies", Name: "Bench", Roots: []string{"library"}}}
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	collection := NewMemoryCollection()
	collection.Clock = func() time.Time { return clock }
	deps := Deps{
		Users:          NewMemoryUserStore(),
		DataDir:        t.TempDir(),
		WebDir:         t.TempDir(),
		LibrarySources: sources,
		Collection:     collection,
		Clock:          func() time.Time { return clock },
		TrustedProxies: map[string]bool{},
		AvatarCatalog: []AvatarEntry{
			{ID: "av1", Name: "Actress 00", Source: "gfriends"},
			{ID: "av2", Name: "Extra Actress", Source: "gfriends"},
			{ID: "av3", Name: "Ignored Portrait", Source: "other"},
		},
	}
	return New(deps), sources, collection
}

// TestOverviewGoldenParity locks the Go overview payloads and weak ETags to the
// Python payloads. Six missing-file pages use v2 ID order instead of business dates.
func TestOverviewGoldenParity(t *testing.T) {
	golden := loadGolden(t)
	srv, sources, _ := newLibraryFixtureServer(t)
	libs := sources.libs
	check := func(name string, etag string, payload []byte) {
		t.Helper()
		want, ok := golden[name]
		if !ok {
			t.Fatalf("golden case %q missing", name)
		}
		if string(payload) != want.Payload {
			gotObj, _ := ParseJSON(payload)
			wantObj, _ := ParseJSON([]byte(want.Payload))
			t.Fatalf("payload mismatch for %s\n go: %s\nwant: %s\nparsed go: %s\nparsed py: %s",
				name, truncate(string(payload), 400), truncate(want.Payload, 400),
				truncate(DumpJSONValue(gotObj), 600), truncate(DumpJSONValue(wantObj), 600))
		}
		if etag != want.ETag {
			t.Fatalf("etag mismatch for %s: got %s want %s", name, etag, want.ETag)
		}
		if got := ETagForPayload(payload); got != want.ETag {
			t.Fatalf("etag not derived from payload for %s: %s", name, got)
		}
	}
	type pageCase struct {
		name   string
		limit  int
		offset int
		opts   OverviewOptions
	}
	base := []pageCase{
		{"default", 24, 0, OverviewOptions{}},
		{"page2", 5, 5, OverviewOptions{}},
		{"added_asc", 6, 0, OverviewOptions{Sort: "added_at", Direction: "asc"}},
		{"updated_desc", 6, 0, OverviewOptions{Sort: "updated_at", Direction: "desc"}},
		{"publish_asc", 6, 0, OverviewOptions{Sort: "publish_date", Direction: "asc"}},
		{"publish_desc", 6, 0, OverviewOptions{Sort: "publish_date", Direction: "desc"}},
		{"query", 24, 0, OverviewOptions{Query: "film abc-0003"}},
		{"group_actress", 24, 0, OverviewOptions{GroupBy: "actress", Group: "Actress 03"}},
		{"group_series", 24, 0, OverviewOptions{GroupBy: "series", Group: "ABC"}},
		{"clamped_offset", 5, 100, OverviewOptions{}},
	}
	for _, c := range base {
		etag, payload := srv.lib.OverviewPageJSON(c.limit, c.offset, libs, c.opts)
		check(c.name, etag, payload)
	}
	type groupCase struct {
		name  string
		by    string
		limit int
		scope string
		query string
		group string
	}
	for _, c := range []groupCase{
		{"groups_actress", "actress", 24, "existing", "", ""},
		{"groups_producer", "producer", 5, "existing", "", ""},
		{"groups_year", "year", 24, "existing", "", ""},
		{"groups_series", "series", 24, "existing", "", ""},
		{"groups_library", "library", 24, "existing", "", ""},
		{"groups_actress_all", "actress", 24, "all", "", ""},
	} {
		etag, payload := srv.lib.OverviewGroupsJSON(c.by, 0, c.limit, c.query, libs, c.scope, c.group, "")
		check(c.name, etag, payload)
	}
	// Media-server merge happens after the local-only golden cases.
	sources.movies = []*OrderedMap{fixtureRemoteMerged(), fixtureRemoteOnly()}
	sources.errors = []string{"Cinema 连接失败"}
	sources.revision++
	etag, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	check("media_merged", etag, payload)
	etag, payload = srv.lib.OverviewGroupsJSON("library", 0, 24, "", libs, "existing", "", "")
	check("media_groups_library", etag, payload)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
