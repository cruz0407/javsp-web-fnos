package mediatime

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	hmnOriginalMTime = int64(1797624299090515317)
	jurOriginalMTime = int64(1796569888092046067)
)

func createRepairDB(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dataDir, repairDBFileName)))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY, film_id TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS commits (
			job_id TEXT PRIMARY KEY,
			phase TEXT NOT NULL,
			original_meta TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func insertRepairCommit(t *testing.T, db *sql.DB, jobID, filmID, phase, originalMeta, createdAt string) {
	t.Helper()
	if _, err := db.Exec(`INSERT OR IGNORE INTO jobs(id,film_id) VALUES(?,?)`, jobID, filmID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO commits(job_id,phase,original_meta,created_at) VALUES(?,?,?,?)`,
		jobID, phase, originalMeta, createdAt); err != nil {
		t.Fatal(err)
	}
}

func TestResolvePrefersBirthTimeAndFallsBackToMtime(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "film.mp4")
	mtime := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	btime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeVideoAt(t, video, mtime)

	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(path string) (int64, bool) {
		if canonicalPath(path) == canonicalPath(video) {
			return btime.UnixNano(), true
		}
		return 0, false
	})
	got := resolver.Resolve(context.Background(), []string{video})
	if !got.OK || got.NS != btime.UnixNano() {
		t.Fatalf("birth time resolve=%+v want %d", got, btime.UnixNano())
	}

	// A filesystem without birth time reports ok=false and falls back to mtime.
	fallback := NewResolver(t.TempDir())
	fallback.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got = fallback.Resolve(context.Background(), []string{video})
	if !got.OK || got.NS != mtime.UnixNano() {
		t.Fatalf("mtime fallback=%+v want %d", got, mtime.UnixNano())
	}
}

func TestResolveRepairOriginalTimeBeatsNewFileTime(t *testing.T) {
	dataDir := t.TempDir()
	db := createRepairDB(t, dataDir)
	defer db.Close()
	insertRepairCommit(t, db, "j_hmn", "HMN-446", "cleaned",
		`{"dev":7,"ino":100,"size":1024,"mtime_ns":`+strconv.FormatInt(hmnOriginalMTime, 10)+`}`, "2027-01-02T16:10:00Z")

	root := t.TempDir()
	video := filepath.Join(root, "HMN-446.mp4")
	// The repaired file has a fresh inode: both mtime and birth time are "now".
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeVideoAt(t, video, repaired)

	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(path string) (int64, bool) {
		if canonicalPath(path) == canonicalPath(video) {
			return repaired.UnixNano(), true
		}
		return 0, false
	})
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if got[0].OK != true || got[0].NS != hmnOriginalMTime {
		t.Fatalf("repaired resolve=%+v want original %d", got[0], hmnOriginalMTime)
	}
	// A film without the repair record still uses its real file time.
	other := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"OTHER-001"}, Paths: []string{video}},
	})
	if !other[0].OK || other[0].NS != repaired.UnixNano() {
		t.Fatalf("unrepaired film=%+v want %d", other[0], repaired.UnixNano())
	}
}

func TestResolveRepairPrefersRecordedBirthTime(t *testing.T) {
	dataDir := t.TempDir()
	db := createRepairDB(t, dataDir)
	defer db.Close()
	btime := int64(1797624000000000000)
	insertRepairCommit(t, db, "j_new", "JUR-769", "verified_installed",
		`{"mtime_ns":`+strconv.FormatInt(jurOriginalMTime, 10)+`,"btime_ns":`+strconv.FormatInt(btime, 10)+`}`, "2027-01-02T18:08:00Z")

	video := filepath.Join(t.TempDir(), "JUR-769.mp4")
	writeVideoAt(t, video, time.Date(2027, 1, 2, 18, 8, 0, 0, time.UTC))
	resolver := NewResolver(dataDir)
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"JUR-769"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != btime {
		t.Fatalf("recorded btime=%+v want %d", got[0], btime)
	}
}

func TestResolveRepairIgnoresPreReplacementPhases(t *testing.T) {
	dataDir := t.TempDir()
	db := createRepairDB(t, dataDir)
	defer db.Close()
	insertRepairCommit(t, db, "j_prepared", "FILM-1", "prepared",
		`{"mtime_ns":`+strconv.FormatInt(hmnOriginalMTime, 10)+`}`, "2027-01-02T16:00:00Z")
	insertRepairCommit(t, db, "j_backup", "FILM-2", "backup_ready",
		`{"mtime_ns":`+strconv.FormatInt(hmnOriginalMTime, 10)+`}`, "2027-01-02T16:01:00Z")

	root := t.TempDir()
	btime := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	video := filepath.Join(root, "film.mp4")
	writeVideoAt(t, video, time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC))
	resolver := NewResolver(dataDir)
	resolver.SetStatFunc(func(path string) (int64, bool) {
		if canonicalPath(path) == canonicalPath(video) {
			return btime.UnixNano(), true
		}
		return 0, false
	})
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"FILM-1"}, Paths: []string{video}},
		{IDs: []string{"FILM-2"}, Paths: []string{video}},
	})
	for i := range got {
		if !got[i].OK || got[i].NS != btime.UnixNano() {
			t.Fatalf("query %d=%+v want birth time %d", i, got[i], btime.UnixNano())
		}
	}
}

func TestResolveRepairLatestCommitWinsAndMatchesAnyFilmID(t *testing.T) {
	dataDir := t.TempDir()
	db := createRepairDB(t, dataDir)
	defer db.Close()
	older := int64(1700000000000000000)
	newer := int64(1700000001000000000)
	insertRepairCommit(t, db, "j_old", "TASK-1", "cleaned",
		`{"mtime_ns":`+strconv.FormatInt(older, 10)+`}`, "2027-01-02T10:00:00Z")
	insertRepairCommit(t, db, "j_new", "TASK-1", "installed",
		`{"mtime_ns":`+strconv.FormatInt(newer, 10)+`}`, "2027-01-02T11:00:00Z")

	video := filepath.Join(t.TempDir(), "film.mp4")
	writeVideoAt(t, video, time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	resolver := NewResolver(dataDir)
	// A merged film whose group task_id is the repaired film id must match too.
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"merged-rep", "TASK-1"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != newer {
		t.Fatalf("latest repair=%+v want %d", got[0], newer)
	}
}

func TestResolveRepairDBMissingOrMalformedIsSafe(t *testing.T) {
	root := t.TempDir()
	video := filepath.Join(root, "film.mp4")
	mtime := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	writeVideoAt(t, video, mtime)

	// No repair database at all.
	resolver := NewResolver(t.TempDir())
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"FILM-1"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != mtime.UnixNano() {
		t.Fatalf("missing repair db=%+v want %d", got[0], mtime.UnixNano())
	}

	// A repair database without the expected tables must not fail resolution.
	dataDir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dataDir, repairDBFileName)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE unrelated (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	resolver = NewResolver(dataDir)
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got = resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"FILM-1"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != mtime.UnixNano() {
		t.Fatalf("malformed repair db=%+v want %d", got[0], mtime.UnixNano())
	}
}

func TestResolveRepairCacheExpiresAfterTTL(t *testing.T) {
	dataDir := t.TempDir()
	video := filepath.Join(t.TempDir(), "film.mp4")
	repaired := time.Date(2027, 1, 2, 16, 10, 0, 0, time.UTC)
	writeVideoAt(t, video, repaired)

	resolver := NewResolver(dataDir)
	now := time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)
	resolver.now = func() time.Time { return now }
	resolver.SetStatFunc(func(string) (int64, bool) { return 0, false })
	got := resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != repaired.UnixNano() {
		t.Fatalf("before repair record=%+v", got[0])
	}

	db := createRepairDB(t, dataDir)
	insertRepairCommit(t, db, "j_hmn", "HMN-446", "cleaned",
		`{"mtime_ns":`+strconv.FormatInt(hmnOriginalMTime, 10)+`}`, "2027-01-02T16:10:00Z")
	db.Close()

	// Still cached as "no repair record" inside the TTL.
	got = resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != repaired.UnixNano() {
		t.Fatalf("cached before TTL=%+v", got[0])
	}
	now = now.Add(CacheTTL + time.Second)
	got = resolver.ResolveQueries(context.Background(), []Query{
		{IDs: []string{"HMN-446"}, Paths: []string{video}},
	})
	if !got[0].OK || got[0].NS != hmnOriginalMTime {
		t.Fatalf("after TTL=%+v want %d", got[0], hmnOriginalMTime)
	}
}
