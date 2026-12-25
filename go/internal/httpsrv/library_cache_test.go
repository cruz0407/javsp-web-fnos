package httpsrv

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain pins the legacy library cache tests to the pre-259 per-request
// availability pass (JAVSP_LIBRARY_AVAILABILITY_TTL=0). The 259 M-4 TTL suite
// (library_availability_ttl_test.go) sets the field explicitly on its own
// servers and covers the production default.
func TestMain(m *testing.M) {
	previous, hadPrevious := os.LookupEnv(availabilityTTLEnv)
	_ = os.Setenv(availabilityTTLEnv, "0")
	code := m.Run()
	if hadPrevious {
		_ = os.Setenv(availabilityTTLEnv, previous)
	} else {
		_ = os.Unsetenv(availabilityTTLEnv)
	}
	os.Exit(code)
}

type statSources struct {
	mu              sync.Mutex
	items           []*OrderedMap
	revision        int
	deleted         []string
	statCalls       int64 // per-path probes (Deps.Stat)
	infoCalls       int64 // directory probes (Deps.StatInfo)
	statDelay       time.Duration
	stat            func(string) error
	info            func(string) (os.FileInfo, error)
	statLog         []string
	infoLog         []string
	libs            []Library
	roots           []string
	catalogRevCalls int64
}

func (s *statSources) recordStat(path string) {
	s.mu.Lock()
	s.statLog = append(s.statLog, path)
	s.mu.Unlock()
}

func (s *statSources) recordInfo(path string) {
	s.mu.Lock()
	s.infoLog = append(s.infoLog, path)
	s.mu.Unlock()
}

// resetProbes clears the probe logs and counters between assertions.
func (s *statSources) resetProbes() {
	atomic.StoreInt64(&s.statCalls, 0)
	atomic.StoreInt64(&s.infoCalls, 0)
	s.mu.Lock()
	s.statLog = nil
	s.infoLog = nil
	s.mu.Unlock()
}

func (s *statSources) probeLog() (paths []string, dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.statLog...), append([]string{}, s.infoLog...)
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
func (s *statSources) CatalogMetrics() *OrderedMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return NewOrderedMap().Set("total", len(s.items))
}
func (s *statSources) MediaCatalog() ([]*OrderedMap, []string) { return nil, nil }
func (s *statSources) MediaRevision() string                   { return "0" }
func (s *statSources) ListPathMappings() []PathMapping         { return nil }
func (s *statSources) Libraries() []Library                    { return s.libs }
func (s *statSources) Stat(path string) error {
	atomic.AddInt64(&s.statCalls, 1)
	s.recordStat(path)
	if s.statDelay > 0 {
		time.Sleep(s.statDelay)
	}
	if s.stat != nil {
		return s.stat(path)
	}
	_, err := os.Stat(path)
	return err
}

// StatInfo is the directory-level probe of the availability cache.
func (s *statSources) StatInfo(path string) (os.FileInfo, error) {
	atomic.AddInt64(&s.infoCalls, 1)
	s.recordInfo(path)
	if s.statDelay > 0 {
		time.Sleep(s.statDelay)
	}
	if s.info != nil {
		return s.info(path)
	}
	return os.Stat(path)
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
		StatInfo:       src.StatInfo,
		TrustedProxies: map[string]bool{},
		Clock:          func() time.Time { return clock },
	}
	return New(deps), src, root
}

// TestStatCacheHitAndExternalDeletion replaces the pre-B10 per-request stat
// parity assertion with the cache contract: a warm overview answers from the
// directory snapshot (no per-path stat), and an external deletion is still
// noticed on the very next request without a TTL.
func TestStatCacheHitAndExternalDeletion(t *testing.T) {
	srv, src, root := newStatFixtureServer(t)
	libs := src.libs
	etag1, payload1 := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if len(payload1) == 0 {
		t.Fatal("empty payload")
	}
	// Cold build: all three films live in one directory, so the build probes
	// the directory once and each film path once.
	if calls := atomic.LoadInt64(&src.statCalls); calls != 3 {
		t.Fatalf("cold build path probes = %d, want 3", calls)
	}
	if dirs := atomic.LoadInt64(&src.infoCalls); dirs != 1 {
		t.Fatalf("cold build directory probes = %d, want 1", dirs)
	}

	// Warm request: the directory snapshot answers every path, so the only
	// filesystem probe is the directory signature itself.
	src.resetProbes()
	etag2, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag2 != etag1 {
		t.Fatal("unchanged request etag differs")
	}
	if calls := atomic.LoadInt64(&src.statCalls); calls != 0 {
		t.Fatalf("cache hit probed %d film paths, want 0", calls)
	}
	if dirs := atomic.LoadInt64(&src.infoCalls); dirs != 1 {
		t.Fatalf("cache hit directory probes = %d, want 1", dirs)
	}
	stats := srv.lib.LibraryCacheStats()
	if stats["stat_reuse"] < 3 {
		t.Fatalf("expected 3 reused verdicts, got %v", stats)
	}

	// External deletion is noticed on the very next request, without a TTL.
	if err := os.Remove(filepath.Join(root, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	src.resetProbes()
	etag3, payload3 := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag3 == etag2 {
		t.Fatal("deletion did not change the etag")
	}
	parsed, _ := ParseJSON(payload3)
	obj := parsed.(*OrderedMap)
	if total, _ := toFloat(mustGet(obj, "total")); total != 2 {
		t.Fatalf("expected 2 films after deletion, got %v", total)
	}
	// Only the moved directory was refreshed: its three known paths were
	// re-probed, nothing else.
	if calls := atomic.LoadInt64(&src.statCalls); calls != 3 {
		t.Fatalf("directory refresh path probes = %d, want 3", calls)
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) == 0 || deleted[0] != "A-0002" {
		t.Fatalf("deleted catalog entries %v", deleted)
	}

	// The deletion bumped the catalog revision, so the next request rebuilds
	// the collection from the remaining two films (one probe each), and the
	// request after that is a pure directory-signature hit again.
	src.resetProbes()
	etag4, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag4 != etag3 {
		t.Fatal("post-deletion etag is unstable")
	}
	if calls := atomic.LoadInt64(&src.statCalls); calls != 2 {
		t.Fatalf("post-deletion rebuild probed %d paths, want 2", calls)
	}
	src.resetProbes()
	etag5, _ := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag5 != etag3 {
		t.Fatal("post-deletion etag is unstable")
	}
	if calls := atomic.LoadInt64(&src.statCalls); calls != 0 {
		t.Fatalf("post-deletion cache hit probed %d paths, want 0", calls)
	}
	if dirs := atomic.LoadInt64(&src.infoCalls); dirs != 1 {
		t.Fatalf("post-deletion cache hit directory probes = %d, want 1", dirs)
	}

	// A file that is not missing under the root is kept (stat error is not a deletion).
	src2 := &statSources{roots: []string{root}}
	src2.libs = libs
	src2.items = []*OrderedMap{statFilm("B-0001", filepath.Join(root, "B-0001.mp4"))}
	src2.stat = func(string) error { return os.ErrPermission }
	srv2 := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src2, MediaRoots: func() []string { return []string{root} },
		Stat: src2.Stat, StatInfo: src2.StatInfo, TrustedProxies: map[string]bool{}})
	_, payload := srv2.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	parsed, _ = ParseJSON(payload)
	if total, _ := toFloat(mustGet(parsed.(*OrderedMap), "total")); total != 1 {
		t.Fatalf("non-ENOENT stat error dropped a film: %v", total)
	}
	// An unreadable directory (non-ENOENT) falls back to per-path probes and
	// still never deletes a film.
	src3 := &statSources{roots: []string{root}}
	src3.libs = libs
	src3.items = []*OrderedMap{statFilm("C-0001", filepath.Join(root, "C-0001.mp4"))}
	src3.info = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	src3.stat = func(string) error { return os.ErrPermission }
	srv3 := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src3, MediaRoots: func() []string { return []string{root} },
		Stat: src3.Stat, StatInfo: src3.StatInfo, TrustedProxies: map[string]bool{}})
	_, payload = srv3.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	parsed, _ = ParseJSON(payload)
	if total, _ := toFloat(mustGet(parsed.(*OrderedMap), "total")); total != 1 {
		t.Fatalf("unreadable directory dropped a film: %v", total)
	}
}

// TestStatCacheIncrementalInvalidation covers the invalidation matrix: a moved
// directory is refreshed on its own, an unchanged one keeps its snapshot, a
// catalog revision bump re-probes everything, and a vanished directory still
// drops its films.
func TestStatCacheIncrementalInvalidation(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "A")
	dirB := filepath.Join(root, "B")
	for _, dir := range []string{dirA, dirB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{
		filepath.Join(dirA, "A-0001.mp4"), filepath.Join(dirA, "A-0002.mp4"), filepath.Join(dirA, "A-0003.mp4"),
		filepath.Join(dirB, "B-0001.mp4"), filepath.Join(dirB, "B-0002.mp4"), filepath.Join(dirB, "B-0003.mp4"),
	}
	for _, p := range paths {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := &statSources{roots: []string{root}}
	src.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{root}}}
	for i, p := range paths {
		src.items = append(src.items, statFilm(fmt.Sprintf("F-%04d", i+1), p))
	}
	srv := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src, MediaRoots: func() []string { return []string{root} },
		Stat: src.Stat, StatInfo: src.StatInfo, TrustedProxies: map[string]bool{}})
	_, payload := srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 6 {
		t.Fatalf("cold total = %v, want 6", total)
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 6 || dirs != 2 {
		t.Fatalf("cold probes = %d paths / %d dirs, want 6/2", calls, dirs)
	}

	// Warm: two directory signatures only.
	src.resetProbes()
	srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 0 || dirs != 2 {
		t.Fatalf("warm probes = %d paths / %d dirs, want 0/2", calls, dirs)
	}

	// A change inside dir A refreshes dir A only; dir B keeps its snapshot.
	if err := os.Remove(filepath.Join(dirA, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	src.resetProbes()
	_, payload = srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 5 {
		t.Fatalf("total after in-dir deletion = %v, want 5", total)
	}
	probedPaths, probedDirs := src.probeLog()
	dirBNorm := osNormCase(dirB) + string(os.PathSeparator)
	for _, p := range probedPaths {
		if strings.HasPrefix(osNormCase(p), dirBNorm) {
			t.Fatalf("unchanged directory was re-probed: %s", p)
		}
	}
	if len(probedPaths) != 3 {
		t.Fatalf("refreshed %d paths, want the 3 known paths of dir A: %v", len(probedPaths), probedPaths)
	}
	// Each directory is validated once per pass; the deletion request runs the
	// availability pass and then the collection rebuild, so two passes at most.
	dirCounts := map[string]int{}
	for _, dir := range probedDirs {
		dirCounts[osNormCase(dir)]++
	}
	if len(dirCounts) != 2 || dirCounts[osNormCase(dirA)] == 0 || dirCounts[osNormCase(dirB)] == 0 {
		t.Fatalf("unexpected directory signature probes: %v", probedDirs)
	}
	for dir, count := range dirCounts {
		if count > 2 {
			t.Fatalf("directory %s signature probed %d times in one request", dir, count)
		}
	}

	// A file replaced (delete + recreate with the same name) moves the
	// directory signature but must not drop the film: the entry is still there.
	if err := os.Remove(filepath.Join(dirA, "A-0003.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirA, "A-0003.mp4"), []byte("xy"), 0o644); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	src.deleted = nil
	src.mu.Unlock()
	src.resetProbes()
	_, payload = srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 5 {
		t.Fatalf("total after in-place replacement = %v, want 5", total)
	}
	src.mu.Lock()
	replaced := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(replaced) != 0 {
		t.Fatalf("replaced file was treated as a deletion: %v", replaced)
	}

	// A catalog revision bump drops every snapshot and re-probes all paths.
	src.mu.Lock()
	src.revision++
	src.mu.Unlock()
	src.resetProbes()
	srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if calls := atomic.LoadInt64(&src.statCalls); calls == 0 {
		t.Fatalf("revision bump did not re-probe paths (stats=%v)", srv.lib.LibraryCacheStats())
	}
	// The rebuilt snapshot is cached again.
	src.resetProbes()
	srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if calls := atomic.LoadInt64(&src.statCalls); calls != 0 {
		t.Fatalf("post-revision warm request probed %d paths, want 0", calls)
	}

	// A vanished film folder is still a deletion: the directory cannot be
	// stat'ed, so the pass falls back to per-path probes and drops it.
	if err := os.RemoveAll(dirB); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	src.deleted = nil
	src.mu.Unlock()
	src.resetProbes()
	_, payload = srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 2 {
		t.Fatalf("total after folder removal = %v, want 2 (A-0001, A-0003)", total)
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) != 3 {
		t.Fatalf("deleted catalog entries = %v, want the 3 dir B films", deleted)
	}
}

func TestDirOfAndDirSignatureBasics(t *testing.T) {
	cases := map[string]string{
		"/media/A-1/A-1.mp4":   "/media/A-1",
		"/media/ABC-123.mp4":   "/media",
		"/A-1.mp4":             "/",
		`C:\media\A-1\A-1.mp4`: `C:\media\A-1`,
		`C:\A-1.mp4`:           `C:\`,
		"relative/A-1.mp4":     "relative",
	}
	for input, want := range cases {
		if got := dirOf(input); got != want {
			t.Errorf("dirOf(%q) = %q, want %q", input, got, want)
		}
	}
	dir := t.TempDir()
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Windows directory LastWriteTime has a coarse update tick; ensure the
	// subsequent create falls in a later tick so the signature moves.
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "A-1.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirSignatureOf(before) == dirSignatureOf(after) {
		t.Fatal("adding a file inside the directory must move its signature")
	}
	// An unchanged directory keeps its signature.
	same, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirSignatureOf(after) != dirSignatureOf(same) {
		t.Fatal("unchanged directory signature moved")
	}
}

// TestStatCachePerFilmDirectoryKeepsOneProbePerFilm pins the layout rule: when
// every film has its own directory the snapshot would add a syscall, so the
// plain per-path probe stays (Python parity, no regression).
func TestStatCachePerFilmDirectoryKeepsOneProbePerFilm(t *testing.T) {
	root := t.TempDir()
	src := &statSources{roots: []string{root}}
	src.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{root}}}
	for index := 0; index < 4; index++ {
		code := fmt.Sprintf("P-%04d", index+1)
		dir := filepath.Join(root, code)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		video := filepath.Join(dir, code+".mp4")
		if err := os.WriteFile(video, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		src.items = append(src.items, statFilm(code, video))
	}
	srv := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src, MediaRoots: func() []string { return []string{root} },
		Stat: src.Stat, StatInfo: src.StatInfo, TrustedProxies: map[string]bool{}})
	_, payload := srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 4 {
		t.Fatalf("total = %v, want 4", total)
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 4 || dirs != 0 {
		t.Fatalf("one-film directories: %d path probes / %d dir probes, want 4/0", calls, dirs)
	}
	// Warm requests cost exactly the same one probe per film as Python.
	src.resetProbes()
	srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 4 || dirs != 0 {
		t.Fatalf("warm one-film directories: %d path probes / %d dir probes, want 4/0", calls, dirs)
	}
	// The deletion is still immediate.
	if err := os.Remove(filepath.Join(root, "P-0002", "P-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	_, payload = srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("total after deletion = %v, want 3", total)
	}
}

func mustParse(t *testing.T, payload []byte) *OrderedMap {
	t.Helper()
	parsed, _ := ParseJSON(payload)
	obj, ok := parsed.(*OrderedMap)
	if !ok {
		t.Fatalf("payload is not an object")
	}
	return obj
}

func TestConcurrentIdenticalRequestsShareOneStatPass(t *testing.T) {
	srv, src, _ := newStatFixtureServer(t)
	libs := src.libs
	// Warm the collection and directory snapshot caches.
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	srv.lib.ResetLibraryCacheStats()
	src.resetProbes()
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
	// The single-flight availability pass is shared: one directory signature
	// probe and no per-path probes for the three concurrent requests.
	if dirs := atomic.LoadInt64(&src.infoCalls); dirs != 1 {
		t.Fatalf("expected one shared directory probe, got %d", dirs)
	}
	if calls := atomic.LoadInt64(&src.statCalls); calls != 0 {
		t.Fatalf("expected no per-path probes on a warm snapshot, got %d", calls)
	}
	stats := srv.lib.LibraryCacheStats()
	if stats["check_reuse"] < 2 {
		t.Fatalf("expected check_reuse>=2, got %v", stats)
	}
}

// TestConcurrentIdenticalRequestsShareOneColdStatPass keeps the pre-B10
// single-flight contract for a cold pass: concurrent identical requests run
// the availability pass once.
func TestConcurrentIdenticalRequestsShareOneColdStatPass(t *testing.T) {
	srv, src, _ := newStatFixtureServer(t)
	libs := src.libs
	// Build the collection first, then drop only the snapshot cache so the
	// availability pass runs cold (three per-path probes, one directory probe).
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	srv.lib.stat.reset()
	srv.lib.ResetLibraryCacheStats()
	src.resetProbes()
	src.statDelay = 60 * time.Millisecond

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{Query: ""})
		}()
	}
	close(start)
	wg.Wait()
	if calls := atomic.LoadInt64(&src.statCalls); calls != 3 {
		t.Fatalf("expected one shared cold stat pass (3 path probes), got %d", calls)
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

func (c *captureTaskSource) ListTaskSummaries(q TaskListQuery) (any, error) {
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

// TestStatProbeCountsForGroupedAndPerFilmLayouts pins the syscall budget that
// item 189 B10 reports: a shared directory costs one directory probe per
// request, a one-folder-per-film library keeps one probe per film.
func TestStatProbeCountsForGroupedAndPerFilmLayouts(t *testing.T) {
	const films = 120
	const perDir = 60
	for _, grouped := range []bool{true, false} {
		root := t.TempDir()
		src := &statSources{roots: []string{root}}
		src.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{root}}}
		for index := 0; index < films; index++ {
			code := fmt.Sprintf("G-%05d", index)
			dir := filepath.Join(root, fmt.Sprintf("g%03d", index/perDir))
			if !grouped {
				dir = filepath.Join(root, code)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			video := filepath.Join(dir, code+".mp4")
			if err := os.WriteFile(video, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			src.items = append(src.items, statFilm(code, video))
		}
		srv := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
			LibrarySources: src, MediaRoots: func() []string { return []string{root} },
			Stat: src.Stat, StatInfo: src.StatInfo, TrustedProxies: map[string]bool{}})
		_, payload := srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
		if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != films {
			t.Fatalf("grouped=%v cold total = %v, want %d", grouped, total, films)
		}
		cold := srv.lib.LibraryCacheStats()
		coldPaths, coldDirs := cold["stat_path"], cold["stat_dir"]
		srv.lib.ResetLibraryCacheStats()
		_, payload = srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
		if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != films {
			t.Fatalf("grouped=%v warm total = %v, want %d", grouped, total, films)
		}
		warm := srv.lib.LibraryCacheStats()
		if grouped {
			if coldDirs != 2 || coldPaths != films {
				t.Fatalf("grouped cold probes = %d paths / %d dirs, want %d/2", coldPaths, coldDirs, films)
			}
			if warm["stat_path"] != 0 || warm["stat_dir"] != 2 {
				t.Fatalf("grouped warm probes = %d paths / %d dirs, want 0/2", warm["stat_path"], warm["stat_dir"])
			}
		} else {
			if coldDirs != 0 || coldPaths != films {
				t.Fatalf("per-film cold probes = %d paths / %d dirs, want %d/0", coldPaths, coldDirs, films)
			}
			if warm["stat_path"] != films || warm["stat_dir"] != 0 {
				t.Fatalf("per-film warm probes = %d paths / %d dirs, want %d/0", warm["stat_path"], warm["stat_dir"], films)
			}
		}
	}
}

// shiftingInfo overrides a directory's mtime so a test can move the snapshot
// signature on demand (the Windows/Linux dirSignatureOf both key on mtime).
type shiftingInfo struct {
	os.FileInfo
	mtime time.Time
}

func (s shiftingInfo) ModTime() time.Time { return s.mtime }

// TestAvailabilityKeepsCatalogWhenMediaRootEmpties is the 189·P14 NAS
// regression: /video was bound to the wrong source and appeared EMPTY, and one
// overview request deleted every durable library_films row (305 films) from
// the NAS data dir. Python keeps a library even when nothing is present, so a
// media root that reports every judged film gone is an unavailable mount, not
// a mass deletion:
//
//   - a cold build against an empty root keeps every record and deletes none;
//   - a warm collection whose root empties keeps the cached films (no rebuild,
//     no deletion) and serves them again as soon as the mount is back;
//   - the verdict stays per root: a genuinely vanished film in a root that
//     still shows other films is still deleted, and a second root that is empty
//     keeps its own films.
func TestAvailabilityKeepsCatalogWhenMediaRootEmpties(t *testing.T) {
	// Cold build while the root reports every judged film gone.
	srv, src, _ := newStatFixtureServer(t)
	src.stat = func(string) error { return os.ErrNotExist }
	_, payload := srv.lib.OverviewPageJSON(24, 0, src.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("empty-root cold total = %v, want 3 (catalog must survive)", total)
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) != 0 {
		t.Fatalf("empty media root deleted catalog entries %v", deleted)
	}

	// Warm collection, then the mount empties (same data dir, files gone, the
	// directory signature moves): the availability pass must not delete.
	srv2, src2, root2 := newStatFixtureServer(t)
	_, payload = srv2.lib.OverviewPageJSON(24, 0, src2.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("warm baseline total = %v, want 3", total)
	}
	base, err := os.Stat(root2)
	if err != nil {
		t.Fatal(err)
	}
	src2.info = func(string) (os.FileInfo, error) {
		return shiftingInfo{FileInfo: base, mtime: base.ModTime().Add(2 * time.Second)}, nil
	}
	src2.stat = func(string) error { return os.ErrNotExist }
	src2.mu.Lock()
	src2.deleted = nil
	src2.mu.Unlock()
	_, payload = srv2.lib.OverviewPageJSON(24, 0, src2.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("emptied-root total = %v, want 3 (catalog must survive)", total)
	}
	src2.mu.Lock()
	deleted = append([]string{}, src2.deleted...)
	src2.mu.Unlock()
	if len(deleted) != 0 {
		t.Fatalf("emptied media root deleted catalog entries %v", deleted)
	}
	// The mount returns: the very same films are served (no library wipe).
	src2.stat = nil
	src2.info = nil
	src2.deleted = nil
	_, payload = srv2.lib.OverviewPageJSON(24, 0, src2.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("restored-root total = %v, want 3", total)
	}

	// Per-root scope: root A still shows a film (one of its films is deleted),
	// root B is empty -> only the vanished root A film is deleted.
	rootA := t.TempDir()
	rootB := t.TempDir()
	a1 := filepath.Join(rootA, "A-0001.mp4")
	a2 := filepath.Join(rootA, "A-0002.mp4")
	b1 := filepath.Join(rootB, "B-0001.mp4")
	b2 := filepath.Join(rootB, "B-0002.mp4")
	for _, p := range []string{a1, a2, b1, b2} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src3 := &statSources{roots: []string{rootA, rootB}}
	src3.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{rootA, rootB}}}
	for _, pair := range [][2]string{{"A-0001", a1}, {"A-0002", a2}, {"B-0001", b1}, {"B-0002", b2}} {
		src3.items = append(src3.items, statFilm(pair[0], pair[1]))
	}
	srv3 := New(Deps{Users: NewMemoryUserStore(), WebDir: t.TempDir(), DataDir: t.TempDir(),
		LibrarySources: src3, MediaRoots: func() []string { return []string{rootA, rootB} },
		Stat: src3.Stat, StatInfo: src3.StatInfo, TrustedProxies: map[string]bool{}})
	_, payload = srv3.lib.OverviewPageJSON(24, 0, src3.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 4 {
		t.Fatalf("two-root cold total = %v, want 4", total)
	}
	// Root A loses one film, root B loses everything.
	if err := os.Remove(a2); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(rootB); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	// rootB is an existing but empty directory: the mount-empty shape.
	src3.mu.Lock()
	src3.deleted = nil
	src3.mu.Unlock()
	_, payload = srv3.lib.OverviewPageJSON(24, 0, src3.libs, OverviewOptions{})
	if total, _ := toFloat(mustGet(mustParse(t, payload), "total")); total != 3 {
		t.Fatalf("two-root total = %v, want 3 (A-0001 plus both empty-root B films)", total)
	}
	src3.mu.Lock()
	deleted = append([]string{}, src3.deleted...)
	src3.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "A-0002" {
		t.Fatalf("two-root deleted = %v, want only A-0002", deleted)
	}
}
