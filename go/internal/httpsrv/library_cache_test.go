package httpsrv

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type statSources struct {
	mu              sync.Mutex
	items           []*OrderedMap
	revision        int
	deleted         []string
	statCalls       int64
	statDelay       time.Duration
	stat            func(string) error
	libs            []Library
	roots           []string
	catalogRevCalls int64
}

func (s *statSources) Catalog() ([]*OrderedMap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*OrderedMap{}, s.items...), nil
}
func (s *statSources) DeleteCatalogEntries(ids []string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
		s.deleted = append(s.deleted, id)
	}
	filtered := s.items[:0]
	for _, item := range s.items {
		if !set[item.String("id")] {
			filtered = append(filtered, item)
		}
	}
	s.items = filtered
	s.revision++
	return len(ids)
}
func (s *statSources) CatalogRevision() string {
	atomic.AddInt64(&s.catalogRevCalls, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("stat:%d", s.revision)
}
func (s *statSources) CatalogMetrics() *OrderedMap             { return NewOrderedMap().Set("total", 3) }
func (s *statSources) MediaCatalog() ([]*OrderedMap, []string) { return nil, nil }
func (s *statSources) MediaRevision() string                   { return "0" }
func (s *statSources) ListPathMappings() []PathMapping         { return nil }
func (s *statSources) Libraries() []Library                    { return s.libs }
func (s *statSources) Stat(path string) error {
	atomic.AddInt64(&s.statCalls, 1)
	if s.statDelay > 0 {
		time.Sleep(s.statDelay)
	}
	if s.stat != nil {
		return s.stat(path)
	}
	_, err := os.Stat(path)
	return err
}

func statFilm(id, video string) *OrderedMap {
	return NewOrderedMap().
		Set("id", id).
		Set("task_type", "scrape").
		Set("status", "succeeded").
		Set("created_at", "2026-01-01T10:00:00+08:00").
		Set("finished_at", "2026-01-01T10:05:00+08:00").
		Set("updated_at", "2026-02-01T11:00:00+08:00").
		Set("input_directory", video).
		Set("file_name", filepath.Base(video)).
		Set("size_bytes", 1024).
		Set("cover_count", 0).
		Set("_video_paths", []any{video}).
		Set("_original_paths", []any{}).
		Set("library_keys", []any{}).
		Set("progress", NewOrderedMap().
			Set("output", NewOrderedMap().Set("save_dir", filepath.Dir(video))).
			Set("metadata", NewOrderedMap().
				Set("dvdid", id).Set("title", "Film "+id).
				Set("actress", []any{"Actress A"}).Set("producer", "Studio").
				Set("publish_date", "2025-01-01").Set("series", "")))
}

func newStatFixtureServer(t *testing.T) (*Server, *statSources, string) {
	t.Helper()
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, "A-0001.mp4"),
		filepath.Join(root, "A-0002.mp4"),
		filepath.Join(root, "A-0003.mp4"),
	}
	for _, p := range paths {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := &statSources{roots: []string{root}}
	src.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{root}}}
	for i, p := range paths {
		src.items = append(src.items, statFilm(fmt.Sprintf("A-%04d", i+1), p))
	}
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	col := NewMemoryCollection()
	col.Clock = func() time.Time { return clock }
	deps := Deps{
		Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src, Collection: col,
		MediaRoots:     func() []string { return []string{root} },
		Stat:           src.Stat,
		TrustedProxies: map[string]bool{},
		Clock:          func() time.Time { return clock },
	}
	return New(deps), src, root
}

func TestPerRequestStatSemanticsAndExternalDeletion(t *testing.T) {
	srv, src, root := newStatFixtureServer(t)
	libs := src.libs
	etag1, payload1 := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if len(payload1) == 0 {
		t.Fatal("empty payload")
	}
	firstCalls := atomic.LoadInt64(&src.statCalls)
	// Build stats each path once, then the availability pass stats again.
	if firstCalls < 3 {
		t.Fatalf("expected per-request stat calls, got %d", firstCalls)
	}
	atomic.StoreInt64(&src.statCalls, 0)
	etag2, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag2 != etag1 {
		t.Fatal("unchanged request etag differs")
	}
	secondCalls := atomic.LoadInt64(&src.statCalls)
	if secondCalls < 3 {
		t.Fatalf("cache hit must still stat every film path, got %d calls", secondCalls)
	}

	// External deletion is noticed on the very next request, without a TTL.
	if err := os.Remove(filepath.Join(root, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	etag3, payload3 := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag3 == etag1 {
		t.Fatal("deletion did not change the etag")
	}
	parsed, _ := ParseJSON(payload3)
	obj := parsed.(*OrderedMap)
	if total, _ := toFloat(mustGet(obj, "total")); total != 2 {
		t.Fatalf("expected 2 films after deletion, got %v", total)
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) == 0 || deleted[0] != "A-0002" {
		t.Fatalf("deleted catalog entries %v", deleted)
	}

	// A file that is not missing under the root is kept (stat error is not a deletion).
	src2 := &statSources{roots: []string{root}}
	src2.libs = libs
	src2.items = []*OrderedMap{statFilm("B-0001", filepath.Join(root, "B-0001.mp4"))}
	src2.stat = func(string) error { return os.ErrPermission }
	srv2 := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src2, MediaRoots: func() []string { return []string{root} }, Stat: src2.Stat,
		TrustedProxies: map[string]bool{}})
	_, payload := srv2.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	parsed, _ = ParseJSON(payload)
	if total, _ := toFloat(mustGet(parsed.(*OrderedMap), "total")); total != 1 {
		t.Fatalf("non-ENOENT stat error dropped a film: %v", total)
	}
}

func TestConcurrentIdenticalRequestsShareOneStatPass(t *testing.T) {
	srv, src, _ := newStatFixtureServer(t)
	libs := src.libs
	// Warm the collection cache (not the availability pass).
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	srv.lib.ResetLibraryCacheStats()
	atomic.StoreInt64(&src.statCalls, 0)
	src.statDelay = 60 * time.Millisecond

	var wg sync.WaitGroup
	etagCh := make(chan string, 3)
	start := make(chan struct{})
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			etag, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{Query: ""})
			etagCh <- etag
		}()
	}
	close(start)
	wg.Wait()
	close(etagCh)
	etags := []string{}
	for etag := range etagCh {
		etags = append(etags, etag)
	}
	if len(etags) != 3 || etags[0] != etags[1] || etags[1] != etags[2] {
		t.Fatalf("concurrent etags differ: %v", etags)
	}
	calls := atomic.LoadInt64(&src.statCalls)
	if calls != 3 {
		t.Fatalf("expected one shared stat pass (3 calls), got %d", calls)
	}
	stats := srv.lib.LibraryCacheStats()
	if stats["check_reuse"] < 2 {
		t.Fatalf("expected check_reuse>=2, got %v", stats)
	}
}

func TestCollectionAndResponseCacheBoundsAndRevisionInvalidation(t *testing.T) {
	srv, src, _ := newStatFixtureServer(t)
	libs := src.libs
	// Collection cache capacity 8 (LRU keyed by revision/config signature).
	for i := 0; i < 11; i++ {
		src.mu.Lock()
		src.revision++
		src.mu.Unlock()
		srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{Query: fmt.Sprintf("q%d", i)})
	}
	if got := srv.lib.collection.Len(); got > 8 {
		t.Fatalf("collection cache exceeded capacity: %d", got)
	}
	// Response cache capacity 64.
	for i := 0; i < 70; i++ {
		srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{Query: fmt.Sprintf("r%d", i)})
	}
	if got := srv.lib.responseCache.Len(); got > 64 {
		t.Fatalf("response cache exceeded capacity: %d", got)
	}

	// Adding a film bumps the revision and changes the payload/etag.
	srv2, src2, root := newStatFixtureServer(t)
	etagBefore, _ := srv2.lib.OverviewPageJSON(24, 0, src2.libs, OverviewOptions{})
	newPath := filepath.Join(root, "A-0004.mp4")
	if err := os.WriteFile(newPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src2.mu.Lock()
	src2.items = append(src2.items, statFilm("A-0004", newPath))
	src2.revision++
	src2.mu.Unlock()
	etagAfter, _ := srv2.lib.OverviewPageJSON(24, 0, src2.libs, OverviewOptions{})
	if etagAfter == etagBefore {
		t.Fatal("revision rotation did not invalidate the payload")
	}
	// CatalogRevision is read on every request (no TTL): at least 2 calls.
	if atomic.LoadInt64(&src2.catalogRevCalls) < 2 {
		t.Fatalf("catalog revision was not read per request: %d", atomic.LoadInt64(&src2.catalogRevCalls))
	}
}

func TestCollectionRulesAndManualChangesInvalidateETag(t *testing.T) {
	srv, src, _ := newStatFixtureServer(t)
	libs := src.libs
	before, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if _, err := srv.Collection.SaveRules(NewOrderedMap().Set("duration_threshold_minutes", 120)); err != nil {
		t.Fatal(err)
	}
	after, payloadAfter := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if after == before {
		t.Fatal("collection rules change did not change the etag")
	}
	parsed, _ := ParseJSON(payloadAfter)
	rules := mustGet(parsed.(*OrderedMap), "collection_rules").(*OrderedMap)
	if v, _ := toFloat(mustGet(rules, "duration_threshold_minutes")); v != 120 {
		t.Fatalf("collection_rules not updated: %v", rules.Keys())
	}

	// Manual judgment change must invalidate the cached page etag.
	beforeManual, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	items, _ := src.Catalog()
	if _, err := srv.Collection.SetManual(items[0], strPtr("collection")); err != nil {
		t.Fatal(err)
	}
	afterManual, manualPayload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if afterManual == beforeManual {
		t.Fatal("manual collection change did not change the etag")
	}
	parsed, _ = ParseJSON(payload)
	if parsed == nil {
		t.Fatal("payload")
	}
	manualParsed, _ := ParseJSON(manualPayload)
	pageItems := mustGet(manualParsed.(*OrderedMap), "items").([]any)
	found := false
	for _, entry := range pageItems {
		item := entry.(*OrderedMap)
		if Coll := item.Map("collection"); Coll != nil && Coll.String("state") == "collection" && Coll.String("source") == "manual" {
			found = true
		}
	}
	if !found {
		t.Fatal("manual collection state not reflected in payload")
	}
}

func strPtr(value string) *string { return &value }

func TestMetricsCacheHalfSecondTTL(t *testing.T) {
	now := 100.0
	fetches := 0
	rev := "g1"
	cache := &MetricsCache{
		TTL:      0.5,
		Clock:    func() float64 { return now },
		Key:      func() string { return "tasks.db" },
		Revision: func() string { return rev },
		Fetch: func() (*OrderedMap, error) {
			fetches++
			return NewOrderedMap().Set("total", fetches), nil
		},
	}
	first, _ := cache.Get()
	second, _ := cache.Get()
	if fetches != 1 || second.String("total") != first.String("total") {
		t.Fatalf("expected cached metrics within TTL, fetches=%d", fetches)
	}
	// Returned values are copies: mutating one must not poison the cache.
	first.Set("total", 999)
	third, _ := cache.Get()
	if third.String("total") == "999" {
		t.Fatal("cached value was shared instead of copied")
	}
	now += 0.49
	if _, _ = cache.Get(); fetches != 1 {
		t.Fatalf("refetched before TTL elapsed: %d", fetches)
	}
	now += 0.02
	fourth, _ := cache.Get()
	if fetches != 2 || fourth.String("total") != "2" {
		t.Fatalf("expected refetch after 0.5s TTL, fetches=%d", fetches)
	}
	// Revision change invalidates immediately.
	rev = "g2"
	if _, _ = cache.Get(); fetches != 3 {
		t.Fatalf("revision change did not invalidate: %d", fetches)
	}
	// Key change invalidates immediately.
	key := "tasks.db"
	cache.Key = func() string { return key }
	key = "other.db"
	if _, _ = cache.Get(); fetches != 4 {
		t.Fatalf("key change did not invalidate: %d", fetches)
	}
}

// TestQueryStringShapePreserved covers the query vocabulary the frontend's
// invalidateQueries predicates depend on (inventory §20#19).
func TestQueryStringShapePreserved(t *testing.T) {
	srv, _, _ := newLibraryFixtureServer(t)
	store := srv.Users.(*MemoryUserStore)
	_, _ = store.UpsertUser("alice", "pw", "operator")
	var gotQuery TaskListQuery
	srv.Deps.TaskSource = &captureTaskSource{onList: func(q TaskListQuery) { gotQuery = q }}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	token := newTestSession(ts.URL, store, "alice")
	client := &http.Client{}

	// Exact prefix shape: /api/tasks?view=manual&... must be accepted as-is.
	resp, body := doJSON(t, client, "GET", ts.URL+"/api/tasks?view=manual&limit=5&offset=2&field=title&status=failed", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 {
		t.Fatalf("manual list: %d %s", resp.StatusCode, body)
	}
	if gotQuery.View != "manual" || gotQuery.Limit == nil || *gotQuery.Limit != 5 || gotQuery.Offset != 2 ||
		gotQuery.Field != "title" || gotQuery.Status != "failed" {
		t.Fatalf("query parsed wrong: %+v", gotQuery)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/tasks", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 || gotQuery.View != "all" || gotQuery.Limit != nil || gotQuery.Offset != 0 ||
		gotQuery.Sort != "created_at" || gotQuery.Direction != "desc" || gotQuery.Field != "all" {
		t.Fatalf("defaults changed: %+v", gotQuery)
	}
	// Invalid vocabulary fails closed with 422 like FastAPI Literal validation.
	for _, query := range []string{"view=nope", "sort=nope", "direction=up", "group_by=nope", "collection=nope", "limit=0", "limit=501", "offset=-1"} {
		resp, _ := doJSON(t, client, "GET", ts.URL+"/api/tasks?"+query, nil,
			map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
		if resp.StatusCode != 422 {
			t.Fatalf("query %q returned %d", query, resp.StatusCode)
		}
	}
}

type captureTaskSource struct {
	onList func(TaskListQuery)
}

func (c *captureTaskSource) ListTaskSummaries(q TaskListQuery) (*OrderedMap, error) {
	if c.onList != nil {
		c.onList(q)
	}
	return NewOrderedMap().Set("items", []any{}).Set("total", 0).Set("limit", 24).Set("offset", 0), nil
}
func (c *captureTaskSource) TaskSelection(TaskListQuery) (*OrderedMap, error) {
	return NewOrderedMap().Set("items", []any{}).Set("total", 0), nil
}
func (c *captureTaskSource) TaskChildren(string) ([]*OrderedMap, error) { return nil, nil }
func (c *captureTaskSource) TaskDetail(string) (*OrderedMap, bool)      { return nil, false }
