package imaging

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPruneCacheThrottledBoundsDirectoryWalk pins the 210 derivative-write
// change: the per-write prune (a full folder walk, 18ms at the 4096-file
// budget) runs at most once per interval, and a later prune still enforces the
// byte budget.
func TestPruneCacheThrottledBoundsDirectoryWalk(t *testing.T) {
	folder := t.TempDir()
	previousInterval := cachePruneInterval
	cachePruneInterval = time.Hour
	t.Cleanup(func() { cachePruneInterval = previousInterval })
	// Start from a clean throttle state for this folder.
	cachePruneLast.Delete(folder)

	for i := 0; i < 6; i++ {
		path := filepath.Join(folder, fmt.Sprintf("%02d.jpg", i))
		if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(folder, "00.jpg")
	if err := pruneCacheThrottled(folder, keep); err != nil {
		t.Fatal(err)
	}
	// Second call inside the interval must be a no-op: add files that a prune
	// would otherwise consider, then assert they survive.
	for i := 6; i < 10; i++ {
		path := filepath.Join(folder, fmt.Sprintf("%02d.jpg", i))
		if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	throttled := time.Now()
	last, _ := cachePruneLast.Load(folder)
	if last == nil {
		t.Fatal("throttled prune did not record its timestamp")
	}
	if err := pruneCacheThrottled(folder, keep); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 10 {
		t.Fatalf("throttled prune removed files: %d entries want 10", len(entries))
	}

	// Force the interval to elapse: the next call prunes again.
	cachePruneLast.Store(folder, time.Now().Add(-2*time.Hour).UnixNano())
	previousMaxFiles := CacheMaxFiles
	CacheMaxFiles = 4
	t.Cleanup(func() { CacheMaxFiles = previousMaxFiles })
	if err := pruneCacheThrottled(folder, keep); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > int(CacheMaxFiles) {
		t.Fatalf("prune after the interval left %d files, budget %d (checked at %v)", len(entries), CacheMaxFiles, throttled)
	}
}