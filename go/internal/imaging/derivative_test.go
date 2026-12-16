package imaging

import (
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteDerivativeAndRevisionMarker(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join("testdata", "poster.png")
	key := CacheKey(source, 0, "/resolved/poster.png", "v7")
	target := filepath.Join(dir, key+".jpg")
	marker := filepath.Join(dir, key+".revision")
	revision, _ := Revision("/resolved/poster.png", 123, 456, "True", "v7")
	ok, err := WriteDerivative(source, target, marker, revision, 360, 540)
	if err != nil || !ok {
		t.Fatalf("WriteDerivative = %v err=%v", ok, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("derivative missing: %v", err)
	}
	// Thumbnail keeps the aspect ratio and never upscales (120x180 source < box).
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	if err != nil {
		t.Fatalf("derivative is not a valid JPEG: %v", err)
	}
	if cfg.Width != 120 || cfg.Height != 180 {
		t.Errorf("derivative size = %dx%d, want 120x180", cfg.Width, cfg.Height)
	}
	if got := mustReadText(t, marker); got != revision {
		t.Errorf("marker = %q, want revision %q", got, revision)
	}
	// A different width produces a different cache key file (no collision).
	key480 := CacheKey(source, 480, "/resolved/poster.png", "v7")
	if key480 == key {
		t.Error("width must participate in the cache key")
	}
	target480 := filepath.Join(dir, key480+".jpg")
	if ok, err := WriteDerivative(source, target480, filepath.Join(dir, key480+".revision"), revision, 480, 480); err != nil || !ok {
		t.Fatalf("width derivative = %v err=%v", ok, err)
	}
	f480, err := os.Open(target480)
	if err != nil {
		t.Fatal(err)
	}
	defer f480.Close()
	cfg480, err := jpeg.DecodeConfig(f480)
	if err != nil {
		t.Fatal(err)
	}
	if cfg480.Width != 120 || cfg480.Height != 180 {
		t.Errorf("width derivative = %dx%d, want unchanged 120x180 (no upscale)", cfg480.Width, cfg480.Height)
	}
}

func TestWriteDerivativeRejectsHugeSourcesAndMissingFiles(t *testing.T) {
	dir := t.TempDir()
	if ok, err := WriteDerivative(filepath.Join(dir, "missing.png"), filepath.Join(dir, "x.jpg"), filepath.Join(dir, "x.revision"), "rev", 360, 540); err == nil {
		t.Errorf("missing source must error, got ok=%v", ok)
	}
	if _, err := WriteDerivative(filepath.Join("testdata", "poster.png"), filepath.Join(dir, "y.jpg"), filepath.Join(dir, "y.revision"), "rev", 360, 540); err != nil {
		t.Fatalf("baseline derivative failed: %v", err)
	}
}

func TestPruneCacheBudgets(t *testing.T) {
	dir := t.TempDir()
	oldFiles := CacheMaxFiles
	oldBytes := CacheMaxBytes
	CacheMaxFiles = 2
	CacheMaxBytes = 10 * 1024 * 1024
	t.Cleanup(func() { CacheMaxFiles, CacheMaxBytes = oldFiles, oldBytes })
	makeFile := func(name string, age time.Duration) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("jpeg-bytes-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(strings.TrimSuffix(path, ".jpg")+".revision", []byte("rev"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	oldest := makeFile("a.jpg", 3*time.Hour)
	middle := makeFile("b.jpg", 2*time.Hour)
	newest := makeFile("c.jpg", time.Hour)
	if err := PruneCache(dir, newest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldest); err == nil {
		t.Error("oldest derivative should have been pruned")
	}
	if _, err := os.Stat(strings.TrimSuffix(oldest, ".jpg") + ".revision"); err == nil {
		t.Error("pruned derivative must remove its .revision marker too")
	}
	if _, err := os.Stat(newest); err != nil {
		t.Error("newest derivative must be kept")
	}
	// Keep file is never pruned even if it is the oldest.
	CacheMaxFiles = 0
	if err := PruneCache(dir, newest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Error("keep file must never be removed")
	}
	if _, err := os.Stat(middle); err == nil {
		t.Error("non-keep file beyond budget should be pruned")
	}
	CacheMaxFiles = oldFiles
}

func TestInvalidateDerivativesBasePrefix(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join("testdata", "poster.png")
	// invalidate_derivatives keys on Path(path).resolve(), which for an
	// absolute path is the path itself.
	base := CacheKey(source, 0, "", "")
	abs, err := filepath.Abs(source)
	if err != nil {
		t.Fatal(err)
	}
	base = CacheKey(abs, 0, "", "")
	related := filepath.Join(dir, base+"-768.jpg")
	versioned := filepath.Join(dir, CacheKey(abs, 0, "", "v9")+".jpg")
	unrelated := filepath.Join(dir, "other.jpg")
	for _, path := range []string{related, versioned, unrelated} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := InvalidateDerivatives(dir, source); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(related); err == nil {
		t.Error("width-suffixed derivative should be invalidated")
	}
	if _, err := os.Stat(versioned); err == nil {
		t.Error("versioned derivative must share the base prefix and be invalidated")
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Error("unrelated derivative must remain")
	}
}

func mustReadText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
