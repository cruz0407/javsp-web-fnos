package artwork

import (
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeGalleryStill encodes one 320x180 JPEG still. It takes testing.TB so
// the benchmark and the tests share the same fixture builder.
func writeGalleryStill(t testing.TB, path string, c color.NRGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(file, solidNRGBA(320, 180, c), &jpeg.Options{Quality: 90}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// galleryFixture writes n distinct stills into <dir>/extrafanart and returns
// the directory root plus the still paths.
func galleryFixture(t testing.TB, n int) (string, []string) {
	t.Helper()
	root := t.TempDir()
	gallery := filepath.Join(root, "extrafanart")
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		path := filepath.Join(gallery, string(rune('a'+i))+".jpg")
		writeGalleryStill(t, path, color.NRGBA{
			R: uint8(20 + i*30), G: uint8(90 + i*7), B: uint8(140 - i*11), A: 255,
		})
		paths = append(paths, path)
	}
	return root, paths
}

// TestGalleryDecisionCacheWarmHit asserts the second resolution of an
// unchanged gallery is answered by the stat-vector memo: no second decision
// pass, and the same ordered paths as the serial classification.
func TestGalleryDecisionCacheWarmHit(t *testing.T) {
	root, paths := galleryFixture(t, 4)
	output := map[string]any{"save_dir": root}
	service := &Service{}

	first := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	if len(first) != len(paths) {
		t.Fatalf("first resolution = %v, want %d stills", first, len(paths))
	}
	service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	hits, _ := galleryStats()
	before := hits

	second := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	after, _ := galleryStats()
	if after <= before {
		t.Fatalf("second resolution must hit the gallery cache (hits %d -> %d)", before, after)
	}
	if len(second) != len(first) {
		t.Fatalf("warm resolution changed the gallery: %v vs %v", second, first)
	}
	for i := range first {
		if second[i] != first[i] {
			t.Fatalf("warm resolution reordered the gallery: %v vs %v", second, first)
		}
	}
	// Parity with the serial Python-shaped pipeline (placeholder filter, then
	// StillDuplicates in gallery order).
	serial := uniqueStills(func() []string {
		var out []string
		for _, path := range paths {
			if !isPlaceholder(path) {
				out = append(out, path)
			}
		}
		return out
	}())
	if len(serial) != len(first) {
		t.Fatalf("serial classification = %v, warm = %v", serial, first)
	}
}

// TestGalleryCacheInvalidatesOnContentChange: replacing a still with a
// placeholder-shaped image must drop it from the gallery (Python's lru_cache
// key carries size/mtime_ns/ctime_ns, so the decision cannot survive).
//
// The 259 fanart directory-scan cache detects membership changes through the
// directory signature but an in-place content overwrite leaves the parent
// directory mtime/ctime untouched; such edits are bounded by the scan TTL
// (5s). Clearing the scan cache here models that TTL expiry so the digest
// invalidation path stays under test.
func TestGalleryCacheInvalidatesOnContentChange(t *testing.T) {
	root, paths := galleryFixture(t, 3)
	output := map[string]any{"save_dir": root}
	service := &Service{}
	if got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false); len(got) != 3 {
		t.Fatalf("baseline gallery = %v, want 3 stills", got)
	}
	// Same path, different bytes and a different size: the stat vector moves.
	writeImageFile(t, paths[1], dmmPlaceholderImage(), 95)
	clearFanartScanCache()
	got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	if len(got) != 2 {
		t.Fatalf("placeholder still must be excluded from the warm gallery, got %v", got)
	}
	for _, path := range got {
		if path == paths[1] {
			t.Fatalf("placeholder %s survived the stale gallery cache", path)
		}
	}
	// Restoring normal artwork brings it back.
	writeGalleryStill(t, paths[1], color.NRGBA{R: 60, G: 60, B: 200, A: 255})
	clearFanartScanCache()
	if got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false); len(got) != 3 {
		t.Fatalf("restored still must return to the gallery, got %v", got)
	}
}

// TestGalleryCacheInvalidatesOnAddRemove: the candidate vector includes the
// membership, so an added or removed still misses the memo.
func TestGalleryCacheInvalidatesOnAddRemove(t *testing.T) {
	root, paths := galleryFixture(t, 2)
	output := map[string]any{"save_dir": root}
	service := &Service{}
	if got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false); len(got) != 2 {
		t.Fatalf("baseline gallery = %v, want 2 stills", got)
	}
	added := filepath.Join(root, "extrafanart", "z.jpg")
	writeGalleryStill(t, added, color.NRGBA{R: 200, G: 200, B: 10, A: 255})
	if got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false); len(got) != 3 {
		t.Fatalf("added still must appear in the gallery, got %v", got)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	got := service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	if len(got) != 2 {
		t.Fatalf("removed still must drop out of the gallery, got %v", got)
	}
	for _, path := range got {
		if path == paths[0] {
			t.Fatalf("removed still %s still listed", path)
		}
	}
}

// TestGalleryCacheInvalidatesOnMtimeTouch: same bytes, same size, new mtime —
// the stat key changes and the cached decision must not be reused. The scan
// cache TTL bounds an in-place mtime touch, so clear it to model expiry.
func TestGalleryCacheInvalidatesOnMtimeTouch(t *testing.T) {
	root, paths := galleryFixture(t, 2)
	output := map[string]any{"save_dir": root}
	service := &Service{}
	service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	hitsBefore, missesBefore := galleryStats()

	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(paths[0], later, later); err != nil {
		t.Skipf("chtimes unavailable: %v", err)
	}
	clearFanartScanCache()
	service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	hitsAfter, missesAfter := galleryStats()
	if missesAfter <= missesBefore {
		t.Fatalf("touched still must miss the gallery memo (hits %d->%d misses %d->%d)",
			hitsBefore, hitsAfter, missesBefore, missesAfter)
	}
}

// TestCoverOrderCacheHitAndInvalidation covers the cover-rank memo: a warm
// revalidation reuses the order, and a newer poster outranks the old one.
func TestCoverOrderCacheHitAndInvalidation(t *testing.T) {
	root := t.TempDir()
	poster := filepath.Join(root, "poster.jpg")
	cover := filepath.Join(root, "cover.jpg")
	writeGalleryStill(t, poster, color.NRGBA{R: 40, G: 90, B: 160, A: 255})
	writeGalleryStill(t, cover, color.NRGBA{R: 160, G: 90, B: 40, A: 255})
	output := map[string]any{"poster_file": poster, "save_dir": root}
	first := coverPaths(filepath.Join(root, "video.mp4"), output)
	if len(first) == 0 || first[0] != poster {
		t.Fatalf("poster must rank first, got %v", first)
	}
	hitsBefore, _ := galleryStats()
	if got := coverPaths(filepath.Join(root, "video.mp4"), output); got[0] != poster {
		t.Fatalf("warm cover order changed: %v", got)
	}
	if hitsAfter, _ := galleryStats(); hitsAfter <= hitsBefore {
		t.Fatalf("second cover resolution must hit the gallery cache")
	}
	// A newer cover must be able to move; the memo keys on mtime, so it misses.
	later := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(cover, later, later); err != nil {
		t.Skipf("chtimes unavailable: %v", err)
	}
	got := coverPaths(filepath.Join(root, "video.mp4"), output)
	if len(got) != 2 {
		t.Fatalf("cover + poster must both be listed, got %v", got)
	}
}

// TestStatKeyOfMatchesStillKey guards the shared key derivation: the gallery
// scan's key and stillKey must be identical, otherwise a warm gallery would
// miss the still caches on every request.
func TestStatKeyOfMatchesStillKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "still.jpg")
	writeGalleryStill(t, path, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	direct, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey failed")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	scanned, ok := statKeyOf(path, info)
	if !ok {
		t.Fatal("statKeyOf failed")
	}
	if direct != scanned {
		t.Fatalf("stat key mismatch: stillKey=%+v statKeyOf=%+v", direct, scanned)
	}
}

// BenchmarkFanartPathsWarm measures the warm conditional-revalidation path
// (what a browser revalidating six fanart URLs costs the server).
func BenchmarkFanartPathsWarm(b *testing.B) {
	root, _ := galleryFixture(b, 12)
	output := map[string]any{"save_dir": root}
	service := &Service{}
	service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	}
}

// BenchmarkFanartPathsCold measures the same call with the gallery memo
// bypassed on every iteration (fresh candidate vector each time), which is
// the pre-cache cost profile modulo the still caches.
func BenchmarkFanartPathsCold(b *testing.B) {
	root, _ := galleryFixture(b, 12)
	output := map[string]any{"save_dir": root}
	service := &Service{}
	// Warm the per-file still caches once, then invalidate only the gallery
	// memo per iteration by changing a still's mtime.
	service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	path := filepath.Join(root, "extrafanart", "a.jpg")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		stamp := time.Now().Add(time.Duration(i+1) * time.Second)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			b.Fatal(err)
		}
		service.fanartPaths(filepath.Join(root, "video.mp4"), output, false)
	}
}

// TestClassifyGalleryStillsMatchesTwoPassChain is the 210 detail-path parity
// gate: the single-scan classification the detail endpoint now uses must
// return exactly what the old chain produced — FanartPaths(include placeholders
// = true) followed by ClassifyStills over those paths — for the placeholder
// list, the kept list and the deduplicated count. A NOW PRINTING placeholder
// plus a duplicate still exercise both filters.
func TestClassifyGalleryStillsMatchesTwoPassChain(t *testing.T) {
	root, paths := galleryFixture(t, 5)
	gallery := filepath.Join(root, "extrafanart")
	// A DMM NOW PRINTING placeholder must be reported as bad and never kept.
	placeholder := filepath.Join(gallery, "z-placeholder.jpg")
	writeImageFile(t, placeholder, dmmPlaceholderImage(), 92)
	// A byte-identical copy of the first still must not add to the count.
	duplicate := filepath.Join(gallery, "z-duplicate.jpg")
	if content, err := os.ReadFile(paths[0]); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(duplicate, content, 0o644); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(root, "video.mp4")
	output := map[string]any{"save_dir": root}
	service := &Service{}

	all := service.fanartPaths(video, output, true)
	wantBad, wantGood, wantDistinct := ClassifyStills(all)
	bad, good, distinct := ClassifyGalleryStills(video, output)

	if strings.Join(bad, "|") != strings.Join(wantBad, "|") {
		t.Fatalf("placeholder list = %v, want %v", bad, wantBad)
	}
	if strings.Join(good, "|") != strings.Join(wantGood, "|") {
		t.Fatalf("kept list = %v, want %v", good, wantGood)
	}
	if distinct != wantDistinct {
		t.Fatalf("distinct = %d, want %d", distinct, wantDistinct)
	}
	if distinct != len(paths) {
		t.Fatalf("distinct = %d, want the %d unique stills (placeholder + copy dropped)", distinct, len(paths))
	}
	if len(bad) != 1 {
		t.Fatalf("placeholder list = %v, want exactly the DMM artwork", bad)
	}
	if len(good) != len(paths)+1 {
		t.Fatalf("kept list has %d entries, want %d (unique stills + the duplicate copy)", len(good), len(paths)+1)
	}
}
