package httpsrv

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mediaSortFilm(id, video, createdAt, addedAt, title, actress string) *OrderedMap {
	metadata := NewOrderedMap().
		Set("dvdid", strings.ToUpper(id)).
		Set("title", title).
		Set("actress", []any{actress}).
		Set("producer", "Studio").
		Set("publish_date", "2025-01-01").
		Set("series", "")
	progress := NewOrderedMap().
		Set("output", NewOrderedMap().Set("save_dir", filepath.Dir(video))).
		Set("metadata", metadata)
	return NewOrderedMap().
		Set("id", id).
		Set("task_type", "scrape").
		Set("status", "succeeded").
		Set("created_at", createdAt).
		Set("finished_at", addedAt).
		Set("updated_at", createdAt).
		Set("added_at", addedAt).
		Set("input_directory", video).
		Set("file_name", filepath.Base(video)).
		Set("size_bytes", 1024).
		Set("cover_count", 1).
		Set("fanart_count", 0).
		Set("_video_paths", []any{video}).
		Set("_original_paths", []any{}).
		Set("library_keys", []any{}).
		Set("progress", progress)
}

func writeMediaSortVideo(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func newMediaSortServer(t *testing.T, items []*OrderedMap, dataDir string) (*Server, *fixtureSources) {
	t.Helper()
	sources := &fixtureSources{items: items}
	clock := func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
	srv := New(Deps{
		Users:          NewMemoryUserStore(),
		DataDir:        dataDir,
		WebDir:         t.TempDir(),
		LibrarySources: sources,
		Collection:     NewMemoryCollection(),
		Clock:          clock,
		TrustedProxies: map[string]bool{},
	})
	// Fixtures set file mtimes with os.Chtimes; emulating a filesystem without
	// birth time keeps those fixtures deterministic on platforms that expose
	// btime. Tests that exercise birth time or repair records set their own
	// StatFunc after creating the server.
	srv.lib.mediaResolver().SetStatFunc(func(string) (int64, bool) { return 0, false })
	return srv, sources
}

func orderedPageIDs(page *OrderedMap) []string {
	items := page.List("items")
	ids := make([]string, 0, len(items))
	for _, raw := range items {
		if item, ok := raw.(*OrderedMap); ok {
			ids = append(ids, item.String("id"))
		}
	}
	return ids
}

func collectLibraryPages(t *testing.T, srv *Server, opts OverviewOptions, limit int) []string {
	t.Helper()
	total := intFromAny(mustGet(srv.lib.OverviewPage(limit, 0, nil, opts), "total"))
	all := make([]string, 0)
	for offset := 0; offset < total; offset += limit {
		page := srv.lib.OverviewPage(limit, offset, nil, opts)
		if got := intFromAny(mustGet(page, "offset")); got != offset {
			t.Fatalf("offset=%d want %d total=%d", got, offset, total)
		}
		all = append(all, orderedPageIDs(page)...)
	}
	return all
}

func TestLibraryOverviewAddedAtSortsByMediaMtime(t *testing.T) {
	root := t.TempDir()
	mtimes := map[string]time.Time{
		"a": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"b": time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
		"c": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		"d": time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}
	items := make([]*OrderedMap, 0, 4)
	for _, id := range []string{"a", "b", "c", "d"} {
		video := filepath.Join(root, id, id+".mp4")
		// a and b have real files; c and d are missing files and fall back to
		// added_at, which must participate in the same global ordering.
		if id == "a" || id == "b" {
			writeMediaSortVideo(t, video, mtimes[id])
		}
		addedAt := mtimes[id].Format("2006-01-02T15:04:05")
		if id == "a" { // the real file mtime must win over the newer added_at
			addedAt = "2027-01-01T00:00:00"
		}
		title := "title " + id
		actress := "Alice"
		if id == "d" {
			title = "alpha title"
			actress = "Bob"
		}
		items = append(items, mediaSortFilm(id, video, "2027-01-02T18:46:00", addedAt, title, actress))
	}
	srv, _ := newMediaSortServer(t, items, t.TempDir())
	desc := collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "desc"}, 2)
	if strings.Join(desc, ",") != "d,b,c,a" {
		t.Fatalf("desc=%v want d,b,c,a", desc)
	}
	asc := collectLibraryPages(t, srv, OverviewOptions{Sort: "added_at", Direction: "asc"}, 3)
	if strings.Join(asc, ",") != "a,c,b,d" {
		t.Fatalf("asc=%v want a,c,b,d", asc)
	}
	// Filters run before the page slice and keep the media-time order.
	filtered := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", Query: "alpha"})
	if got := strings.Join(orderedPageIDs(filtered), ","); got != "d" {
		t.Fatalf("query=%s want d", got)
	}
	grouped := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc", GroupBy: "actress", Group: "Alice"})
	if got := strings.Join(orderedPageIDs(grouped), ","); got != "b,c,a" {
		t.Fatalf("actress group=%s want b,c,a", got)
	}
}

func TestLibraryOverviewAddedAtUsesMediaIndexForMissingFile(t *testing.T) {
	dataDir := t.TempDir()
	root := t.TempDir()
	dbPath := filepath.Join(dataDir, "media_index.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, size INTEGER, mtime_ns INTEGER, ctime_ns INTEGER, ok INTEGER, checked_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "indexed", "indexed.mp4")
	if _, err := db.Exec(`INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?)`,
		osNormCase(missing), 1, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC).UnixNano(), 0, 1, 1); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other", "indexed.mp4")
	existing := filepath.Join(root, "existing", "existing.mp4")
	writeMediaSortVideo(t, existing, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	items := []*OrderedMap{
		mediaSortFilm("indexed", missing, "2027-01-02T18:46:00", "2026-01-01T00:00:00", "indexed", "Alice"),
		mediaSortFilm("other", other, "2027-01-02T18:46:00", "2026-01-01T00:00:00", "other", "Alice"),
		mediaSortFilm("existing", existing, "2027-01-02T18:46:00", "2026-01-01T00:00:00", "existing", "Alice"),
	}
	srv, _ := newMediaSortServer(t, items, dataDir)
	page := srv.lib.OverviewPage(10, 0, nil, OverviewOptions{Sort: "added_at", Direction: "desc"})
	if got := strings.Join(orderedPageIDs(page), ","); got != "indexed,existing,other" {
		t.Fatalf("media_index order=%s want indexed,existing,other", got)
	}
}
