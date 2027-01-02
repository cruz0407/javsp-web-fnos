package mediatime

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func writeVideoAt(t *testing.T, path string, when time.Time) {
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

func createMediaIndex(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dataDir, "media_index.db")))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS media (path TEXT PRIMARY KEY,size INTEGER,identity TEXT,payload TEXT)`,
		`CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY,size INTEGER,mtime_ns INTEGER,ctime_ns INTEGER,ok INTEGER,checked_at INTEGER)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestResolvePrefersRealFileMtime(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "film.mp4")
	want := time.Date(2026, 12, 29, 23, 57, 0, 0, time.UTC)
	writeVideoAt(t, video, want)
	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got := resolver.Resolve(context.Background(), []string{video})
	if !got.OK || got.NS != want.UnixNano() {
		t.Fatalf("resolved=%+v want %d", got, want.UnixNano())
	}
	// A media_index entry with a different time must not override the real file.
	db := createMediaIndex(t, resolver.dataDir)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?)`,
		canonicalPath(video), 1, int64(123), int64(123), 1, 1); err != nil {
		t.Fatal(err)
	}
	got = resolver.Resolve(context.Background(), []string{video})
	if !got.OK || got.NS != want.UnixNano() {
		t.Fatalf("cached real mtime=%+v want %d", got, want.UnixNano())
	}
}

func TestResolveFallsBackToMediaIndexOnlyOnExactPath(t *testing.T) {
	dataDir := t.TempDir()
	db := createMediaIndex(t, dataDir)
	defer db.Close()
	root := t.TempDir()
	missing := filepath.Join(root, "missing.mp4")
	// The real file does not exist; media_index.files carries the scanned mtime.
	if _, err := db.Exec(`INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?)`,
		canonicalPath(missing), 1, int64(111000000000), int64(111000000000), 1, 1); err != nil {
		t.Fatal(err)
	}
	resolver := NewResolver(dataDir)
	got := resolver.Resolve(context.Background(), []string{missing})
	if !got.OK || got.NS != 111000000000 {
		t.Fatalf("files fallback=%+v", got)
	}
	// Another film whose path only shares a basename must not inherit the mtime.
	other := filepath.Join(root, "other", "missing.mp4")
	got = resolver.Resolve(context.Background(), []string{other})
	if got.OK {
		t.Fatalf("wrong basename matched: %+v", got)
	}
}

func TestResolveFallsBackToMediaPayload(t *testing.T) {
	dataDir := t.TempDir()
	db := createMediaIndex(t, dataDir)
	defer db.Close()
	missing := filepath.Join(t.TempDir(), "payload.mp4")
	payload := `{"path":"` + filepath.ToSlash(canonicalPath(missing)) + `","size":1,"mtime_ns":222000000000}`
	if _, err := db.Exec(`INSERT INTO media(path,size,identity,payload) VALUES(?,?,?,?)`,
		canonicalPath(missing), 1, "PAY-001", payload); err != nil {
		t.Fatal(err)
	}
	resolver := NewResolver(dataDir)
	got := resolver.Resolve(context.Background(), []string{missing})
	if !got.OK || got.NS != 222000000000 {
		t.Fatalf("media fallback=%+v", got)
	}
}

func TestResolveUsesFnOSPathMapVariant(t *testing.T) {
	root := t.TempDir()
	hostVideo := filepath.Join(root, "film.mp4")
	want := time.Date(2026, 1, 2, 18, 8, 0, 0, time.UTC)
	writeVideoAt(t, hostVideo, want)
	t.Setenv("JAVSP_FNOS_PATH_MAP", "/video="+filepath.ToSlash(root))
	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	// The task summary uses the container mount path; the host file exists.
	got := resolver.Resolve(context.Background(), []string{"/video/film.mp4"})
	if !got.OK || got.NS != want.UnixNano() {
		t.Fatalf("mapped resolve=%+v want %d", got, want.UnixNano())
	}
}
