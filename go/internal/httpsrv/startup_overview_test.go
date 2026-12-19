package httpsrv

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// startupOverviewServer builds a server over a persisted-shaped catalog of
// `films` records, each in its own directory (the NAS layout: one video per
// film folder), and returns it with the instrumented stat sources.
func startupOverviewServer(t *testing.T, films int) (*Server, *statSources, []Library) {
	t.Helper()
	root := t.TempDir()
	src := &statSources{roots: []string{root}}
	src.libs = []Library{{Key: "local:movies", Name: "Local", Roots: []string{root}}}
	for i := 0; i < films; i++ {
		dir := filepath.Join(root, fmt.Sprintf("film-%03d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		video := filepath.Join(dir, fmt.Sprintf("A-%04d.mp4", i))
		if err := os.WriteFile(video, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		src.items = append(src.items, statFilm(fmt.Sprintf("A-%04d", i), video))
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
	return New(deps), src, src.libs
}

// TestFirstOverviewServesPersistedCatalogWithoutFullRescan guards item 194's
// persisted-index requirement: after a restart the overview reads the durable
// catalog and only probes each film's video path once (the availability pass).
// It never walks or re-scans the media tree (no per-entry directory probe
// beyond the one-per-film availability stat).
func TestFirstOverviewServesPersistedCatalogWithoutFullRescan(t *testing.T) {
	const films = 120
	srv, src, libraries := startupOverviewServer(t, films)
	// Simulate the startup warmup that wire runs once the listener is bound.
	srv.WarmOverview()
	src.resetProbes()

	_, payload := srv.lib.OverviewGroupsJSON("all", 0, 24, "", libraries, "existing", "", "admin:admin")
	if len(payload) == 0 {
		t.Fatal("empty overview-groups payload")
	}
	stats, dirs := src.probeLog()
	if got := atomic.LoadInt64(&src.statCalls); got != films {
		t.Fatalf("first overview per-path stats=%d, want %d (one per film, no full rescan)", got, films)
	}
	if got := atomic.LoadInt64(&src.infoCalls); got != 0 {
		t.Fatalf("first overview directory probes=%d, want 0 for single-path film folders", got)
	}
	if len(stats) != films || len(dirs) != 0 {
		t.Fatalf("probe log stats=%d dirs=%d, want %d/0", len(stats), len(dirs), films)
	}
	// The warm collection entry must have been reused instead of rebuilt.
	counters := srv.LibraryCacheStats()
	if counters["build"] != 1 {
		t.Fatalf("collection builds=%d, want 1 (warmup built it; request reused it)", counters["build"])
	}
	if counters["hit"] < 1 {
		t.Fatalf("collection hits=%d, want >= 1 (warmup cache entry reused)", counters["hit"])
	}
}

// TestWarmOverviewPrebuildsGroupSnapshots asserts the warmup leaves a grouped
// overview request on the cached collection (no rebuild) with only the
// per-request availability pass touching the filesystem.
func TestWarmOverviewPrebuildsGroupSnapshots(t *testing.T) {
	const films = 120
	srv, src, libraries := startupOverviewServer(t, films)
	srv.WarmOverview()
	src.resetProbes()
	_, payload := srv.lib.OverviewGroupsJSON("actress", 0, 24, "", libraries, "existing", "", "admin:admin")
	if len(payload) == 0 {
		t.Fatal("empty overview-groups payload")
	}
	if got := atomic.LoadInt64(&src.statCalls); got != films {
		t.Fatalf("per-path stats=%d, want %d (availability pass only)", got, films)
	}
	counters := srv.LibraryCacheStats()
	if counters["build"] != 1 {
		t.Fatalf("collection builds=%d, want 1 (warmup built it; request reused it)", counters["build"])
	}
}
