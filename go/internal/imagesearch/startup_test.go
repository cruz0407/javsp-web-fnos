package imagesearch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// openStartupTasksDB creates a minimal tasks.db with n library_films rows and
// the single-connection pool production uses (tasks.OpenTaskStore: SetMaxOpenConns(1)).
func openStartupTasksDB(t *testing.T, n int) (*sql.DB, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE library_films (id TEXT PRIMARY KEY, summary TEXT, payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("film-%03d", i)
		video := filepath.Join(root, "media", id, id+".mp4")
		summary, err := json.Marshal(map[string]any{
			"id": id, "input_directory": video,
			"file_organizer": map[string]any{"organized_files": []any{video}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO library_films(id,summary,payload) VALUES(?,?,?)`,
			id, string(summary), string(summary)); err != nil {
			t.Fatal(err)
		}
	}
	return db, dataDir
}

// TestForEachFilmReleasesTasksDBConnectionBeforeCallback guards the item 194
// root cause. tasks.db is opened with a single connection (tasks.OpenTaskStore
// calls SetMaxOpenConns(1)) and forEachFilm iterated the rows cursor while
// invoking fn — which does FUSE stat/readdir/fingerprint and image feature
// extraction for every film. The one connection therefore stayed occupied for
// the entire background scan and every concurrent overview/detail request
// queued behind it (NAS: first overview after a restart = 12.8s, exactly the
// scan duration). fn must be able to query tasks.db immediately.
func TestForEachFilmReleasesTasksDBConnectionBeforeCallback(t *testing.T) {
	const films = 130 // > one 128-row chunk: the second chunk query must release too
	db, dataDir := openStartupTasksDB(t, films)
	idx := NewIndex(IndexDeps{DataDir: dataDir, DB: db, ScanDelay: 1e-9})

	seen := 0
	lastID := ""
	err := idx.forEachFilm(context.Background(), func(film *imageIndexFilm) error {
		seen++
		if film.ID <= lastID {
			return fmt.Errorf("film order moved: %q after %q", film.ID, lastID)
		}
		lastID = film.ID
		// A concurrent overview/detail request reads tasks.db here. With the
		// chunk's rows cursor still open this blocks until the deadline.
		ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		defer cancel()
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM library_films`).Scan(&count); err != nil {
			return fmt.Errorf("tasks.db query blocked during forEachFilm callback at film %d: %w", seen, err)
		}
		if count != films {
			return fmt.Errorf("library_films count=%d want %d", count, films)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("forEachFilm: %v", err)
	}
	if seen != films {
		t.Fatalf("forEachFilm visited %d films, want %d", seen, films)
	}
}

// TestScanCheckpointMeasuresCPUTimeNotWallClock guards the second half of the
// 194 fix: Python's _checkpoint throttles with `time.thread_time()` (CPU time),
// Go used time.Since(started) (wall time). On a slow FUSE mount the blocking
// stat/readdir/read time therefore produced a 2x sleep per film, tripling the
// scan wall time and keeping the background scan busy much longer than the
// actual work.
func TestScanCheckpointMeasuresCPUTimeNotWallClock(t *testing.T) {
	cpu := 10.0
	idx := NewIndex(IndexDeps{
		DataDir:   t.TempDir(),
		ScanDelay: 2,
		CPUClock:  func() float64 { return cpu },
	})
	started := idx.cpu()
	// Blocking media I/O: wall time advances, CPU time does not.
	time.Sleep(30 * time.Millisecond)
	begin := time.Now()
	if err := idx.checkpoint(started); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if elapsed := time.Since(begin); elapsed > 15*time.Millisecond {
		t.Fatalf("checkpoint slept %v for blocking I/O with zero CPU consumed (want ~0)", elapsed)
	}
	// Real CPU work still pays the scan_delay budget: 2 * 0.05s = 100ms.
	cpu += 0.05
	begin = time.Now()
	if err := idx.checkpoint(started); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	elapsed := time.Since(begin)
	if elapsed < 60*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("checkpoint sleep=%v, want ~100ms (scan_delay 2 x 0.05s CPU)", elapsed)
	}
}
