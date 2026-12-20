package readtrace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCategoryBuckets(t *testing.T) {
	cases := map[string]string{
		"/media/CD-001/extrafanart/01.jpg": "original_still",
		"/media/CD-001/poster.jpg":         "original_poster",
		"/media/CD-001/fanart.jpg":         "original_fanart",
		"/media/CD-001/preview.jpg":        "original_preview",
		"/data/thumbnails/abc.jpg":         "thumbnail_cache",
		"/media/CD-001/CD-001.mp4":         "video",
		"/data/image-search.sqlite3":       "index_db",
		"/data/image-search.sqlite3-wal":   "index_db",
		"/data/tasks.db":                   "database",
		"/data/tasks.db-wal":               "database",
		"/usr/share/fonts/cjk.ttf":         "font",
		"/data/config.yml":                 "data_state",
		"/web/assets/app.js":               "static",
		"/media/CD-001/random.jpg":         "image_other",
		"/tmp/some.bin":                    "other",
	}
	for path, want := range cases {
		if got := Category(path); got != want {
			t.Errorf("Category(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestReadFileRecordsOnlyWhenEnabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "extrafanart", "01.jpg")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	Reset()
	SetEnabled(false)
	defer SetEnabled(false)
	if _, err := ReadFile(path); err != nil {
		t.Fatal(err)
	}
	if snap := TakeSnapshot(); snap.Total.Ops != 0 || snap.Total.Bytes != 0 {
		t.Fatalf("disabled ReadFile recorded %+v", snap.Total)
	}
	SetEnabled(true)
	if _, err := ReadFile(path); err != nil {
		t.Fatal(err)
	}
	snap := TakeSnapshot()
	if snap.Total.Ops != 1 || snap.Total.Bytes != 1234 {
		t.Fatalf("total = %+v, want 1 op / 1234 bytes", snap.Total)
	}
	cat := snap.ByCategory["original_still"]
	if cat.Ops != 1 || cat.Bytes != 1234 {
		t.Fatalf("original_still = %+v", cat)
	}
}

func TestOpenStreamingCountsBytesOnClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.jpg")
	if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	Reset()
	SetEnabled(true)
	defer SetEnabled(false)
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 30)
	if _, err := f.Read(buf); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	snap := TakeSnapshot()
	if snap.Total.Ops != 1 || snap.Total.Bytes != 30 {
		t.Fatalf("total = %+v, want 1 op / 30 bytes", snap.Total)
	}
}

func TestSetEnabledFromEnv(t *testing.T) {
	defer SetEnabled(false)
	for _, raw := range []string{"1", "true", "ON", " yes "} {
		if !SetEnabledFromEnv(raw) {
			t.Errorf("%q should enable", raw)
		}
	}
	for _, raw := range []string{"", "0", "false", "no", "off"} {
		if SetEnabledFromEnv(raw) {
			t.Errorf("%q should disable", raw)
		}
	}
}
