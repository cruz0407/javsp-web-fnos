package videocompat

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func openCompatTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLiteSchemaCreatedAndRestartReloadsCache(t *testing.T) {
	media := t.TempDir()
	data := filepath.Join(t.TempDir(), "nested", "data")
	risky := writeFixture(t, media, "risky.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	src := Source{
		Revision: func() string { return "rev-sqlite" },
		Targets: func(context.Context) ([]Target, error) {
			return []Target{{Path: risky, FilmIDs: []string{"film-1", "film-2"}, Title: "风险影片", DVDID: "DEMO-001"}}, nil
		},
	}
	svc := New(data)
	defer svc.Close()
	if want := filepath.Join(data, "video-compatibility.sqlite3"); svc.CachePath() != want {
		t.Fatalf("CachePath = %q, want %q", svc.CachePath(), want)
	}
	if _, err := os.Stat(svc.CachePath()); err != nil {
		t.Fatalf("sqlite cache not created: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(svc.CachePath()); err == nil && info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("sqlite cache mode = %o, want no group/other bits", info.Mode().Perm())
		}
	}

	db := openCompatTestDB(t, svc.CachePath())
	for _, table := range []string{"meta", "entries"} {
		var name string
		if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	var userVersion int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil || userVersion != cacheSchemaVersion {
		t.Fatalf("user_version = %d err=%v", userVersion, err)
	}
	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal_mode = %q err=%v", journal, err)
	}

	if !svc.EnsureScan(src, false) {
		t.Fatal("initial scan did not start")
	}
	waitScan(t, svc)
	if snap := svc.Snapshot(false, ""); snap.Summary.Total != 1 || snap.Summary.Risky != 1 {
		t.Fatalf("snapshot = %+v", snap.Summary)
	}

	var (
		filmIDsJSON, title, state, reason, container, codec, method string
		size, mtimeNS, missing, hasB, risk, tracks                  int64
	)
	if err := db.QueryRow(`SELECT film_ids, title, state, reason, container, video_codec,
		missing_ctts, has_b_frames, risk, detect_method, video_tracks, size, mtime_ns
		FROM entries WHERE path=?`, risky).Scan(
		&filmIDsJSON, &title, &state, &reason, &container, &codec,
		&missing, &hasB, &risk, &method, &tracks, &size, &mtimeNS,
	); err != nil {
		t.Fatalf("entry row: %v", err)
	}
	var filmIDs []string
	if err := json.Unmarshal([]byte(filmIDsJSON), &filmIDs); err != nil || len(filmIDs) != 2 {
		t.Fatalf("film_ids = %q err=%v", filmIDsJSON, err)
	}
	if title != "风险影片" || state != "ok" || missing != 1 || hasB != 1 || risk != 1 || size <= 0 || mtimeNS <= 0 {
		t.Fatalf("stored row = title=%q state=%q missing=%d hasB=%d risk=%d size=%d mtime=%d",
			title, state, missing, hasB, risk, size, mtimeNS)
	}
	if _, err := os.Stat(filepath.Join(data, legacyCacheFileName)); !os.IsNotExist(err) {
		t.Fatalf("sqlite cache must not write legacy JSON (stat err=%v)", err)
	}

	// A new Service instance loads the same snapshot from SQLite.
	var analyzeCalls int32
	reloaded := New(data)
	defer reloaded.Close()
	reloaded.analyze = func(path string) Result { atomic.AddInt32(&analyzeCalls, 1); return Analyze(path) }
	snap := reloaded.Snapshot(false, "")
	if snap.Summary.Total != 1 || snap.Summary.Risky != 1 || len(snap.Items) != 1 {
		t.Fatalf("reloaded snapshot = %+v items=%d", snap.Summary, len(snap.Items))
	}
	if snap.UpdatedAt == "" || snap.Items[0].FilmIDs[1] != "film-2" {
		t.Fatalf("reloaded item = %+v updated=%q", snap.Items[0], snap.UpdatedAt)
	}
	if !reloaded.EnsureScan(src, false) {
		t.Fatal("fresh process should revalidate cached files")
	}
	waitScan(t, reloaded)
	if got := atomic.LoadInt32(&analyzeCalls); got != 0 {
		t.Fatalf("unchanged cache should not re-analyze, calls=%d", got)
	}
}

func TestSQLitePrunesStaleEntriesAndPersistsInvalidation(t *testing.T) {
	media := t.TempDir()
	data := t.TempDir()
	riskyPath := writeFixture(t, media, "a.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	safePath := writeFixture(t, media, "b.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
		slices: []string{"I", "P", "B"},
	})
	revision := "r1"
	targets := []Target{
		{Path: riskyPath, FilmIDs: []string{"film-a"}, Title: "A", DVDID: "DEMO-A"},
		{Path: safePath, FilmIDs: []string{"film-b"}, Title: "B", DVDID: "DEMO-B"},
	}
	src := Source{
		Revision: func() string { return revision },
		Targets:  func(context.Context) ([]Target, error) { return targets, nil },
	}
	svc := New(data)
	defer svc.Close()
	var calls int32
	svc.analyze = func(p string) Result { atomic.AddInt32(&calls, 1); return Analyze(p) }
	if !svc.EnsureScan(src, false) {
		t.Fatal("initial scan did not start")
	}
	waitScan(t, svc)
	db := openCompatTestDB(t, svc.CachePath())
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM entries`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("entries after first scan = %d err=%v", count, err)
	}

	// Drop one target: the stale row must disappear from SQLite and memory.
	targets = targets[1:]
	revision = "r2"
	if !svc.EnsureScan(src, false) {
		t.Fatal("revision change should start scan")
	}
	waitScan(t, svc)
	if err := db.QueryRow(`SELECT count(*) FROM entries`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("entries after prune = %d err=%v", count, err)
	}
	var prunedPath string
	if err := db.QueryRow(`SELECT path FROM entries`).Scan(&prunedPath); err != nil || prunedPath != safePath {
		t.Fatalf("remaining path = %q err=%v", prunedPath, err)
	}

	// Replace the safe file with a missing-ctts + B-frame fixture and bump
	// mtime/size: the verdict must be recomputed and persisted.
	original, err := os.Stat(safePath)
	if err != nil {
		t.Fatal(err)
	}
	riskyBytes := buildMP4(t, fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	if err := os.WriteFile(safePath, riskyBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	newTime := original.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(safePath, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(&calls)
	revision = "r3"
	if !svc.EnsureScan(src, false) {
		t.Fatal("revision change should start scan")
	}
	waitScan(t, svc)
	if got := atomic.LoadInt32(&calls) - before; got != 1 {
		t.Fatalf("changed file analyze calls = %d, want 1", got)
	}
	var risk int
	if err := db.QueryRow(`SELECT risk FROM entries WHERE path=?`, safePath).Scan(&risk); err != nil || risk != 1 {
		t.Fatalf("persisted risk = %d err=%v", risk, err)
	}
	reloaded := New(data)
	defer reloaded.Close()
	if snap := reloaded.Snapshot(false, ""); snap.Summary.Total != 1 || snap.Summary.Risky != 1 {
		t.Fatalf("reloaded after invalidation = %+v", snap.Summary)
	}
}

func TestSQLiteMigratesLegacyJSONOnce(t *testing.T) {
	data := t.TempDir()
	media := t.TempDir()
	first := filepath.Join(media, "legacy-risky.mp4")
	second := filepath.Join(media, "legacy-safe.mp4")
	legacy := cacheFile{
		Version:   cacheVersion,
		UpdatedAt: "2026-01-02T03:04:05Z",
		Revision:  "legacy-rev",
		Entries: map[string]*Entry{
			first: {
				Path: first, FilmIDs: []string{"film-legacy-1"}, Title: "旧风险", DVDID: "DEMO-L1",
				Size: 123, MTimeNS: 456, CheckedAt: "2026-01-02T03:04:05Z",
				Result: Result{
					State: "ok", Reason: "测试", Container: "mp4", VideoCodec: "h264",
					MissingCtts: true, HasBFrames: true, Risk: true,
					DetectMethod: "h264_sps_vui_max_num_reorder_frames",
				},
			},
			second: {
				Path: second, FilmIDs: []string{"film-legacy-2"}, Title: "旧安全", DVDID: "DEMO-L2",
				Size: 789, MTimeNS: 1011, CheckedAt: "2026-01-02T03:04:06Z",
				Result: Result{
					State: "ok", Reason: "测试", Container: "mp4", VideoCodec: "h264",
					MissingCtts: false, HasBFrames: true, Risk: false,
					DetectMethod: "h264_sps_vui_max_num_reorder_frames",
				},
			},
		},
	}
	raw, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(data, legacyCacheFileName)
	if err := os.WriteFile(jsonPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := New(data)
	defer svc.Close()
	snap := svc.Snapshot(false, "")
	if snap.Summary.Total != 2 || snap.Summary.Risky != 1 || snap.UpdatedAt != legacy.UpdatedAt {
		t.Fatalf("migrated snapshot = %+v updated=%q", snap.Summary, snap.UpdatedAt)
	}
	if svc.revision != legacy.Revision {
		t.Fatalf("migrated revision = %q", svc.revision)
	}
	if _, err := os.Stat(jsonPath); !os.IsNotExist(err) {
		t.Fatalf("legacy JSON was not moved aside: %v", err)
	}
	if _, err := os.Stat(jsonPath + ".migrated"); err != nil {
		t.Fatalf("migrated backup missing: %v", err)
	}
	db := openCompatTestDB(t, svc.CachePath())
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM entries`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrated rows = %d err=%v", count, err)
	}
	var revision string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='revision'`).Scan(&revision); err != nil || revision != legacy.Revision {
		t.Fatalf("migrated meta revision = %q err=%v", revision, err)
	}
	svc.Close()

	// A later start reads SQLite and never recreates or rereads JSON.
	reopened := New(data)
	defer reopened.Close()
	if snap := reopened.Snapshot(false, ""); snap.Summary.Total != 2 || snap.Summary.Risky != 1 {
		t.Fatalf("reopened snapshot = %+v", snap.Summary)
	}
	if _, err := os.Stat(jsonPath); !os.IsNotExist(err) {
		t.Fatalf("JSON recreated after migration: %v", err)
	}
}

func TestSQLiteLegacyJSONMigrationValidationAndNoOverwrite(t *testing.T) {
	t.Run("invalid version ignored", func(t *testing.T) {
		data := t.TempDir()
		media := t.TempDir()
		path := filepath.Join(media, "x.mp4")
		raw := []byte(`{"version":99,"revision":"bad","entries":{"` + filepath.ToSlash(path) + `":{"path":"` + filepath.ToSlash(path) + `","result":{"state":"ok","risk":true}}}}`)
		jsonPath := filepath.Join(data, legacyCacheFileName)
		if err := os.WriteFile(jsonPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		svc := New(data)
		defer svc.Close()
		if snap := svc.Snapshot(false, ""); snap.Summary.Total != 0 || snap.Summary.Risky != 0 {
			t.Fatalf("invalid JSON must not populate cache: %+v", snap.Summary)
		}
		if _, err := os.Stat(jsonPath); err != nil {
			t.Fatalf("invalid legacy JSON should remain untouched: %v", err)
		}
		if _, err := os.Stat(jsonPath + ".migrated"); !os.IsNotExist(err) {
			t.Fatalf("invalid legacy JSON must not be marked migrated: %v", err)
		}
	})

	t.Run("non-empty database wins over legacy file", func(t *testing.T) {
		data := t.TempDir()
		media := t.TempDir()
		existing := writeFixture(t, media, "existing.mp4", fixtureSpec{
			codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
			slices: []string{"I", "P", "B"},
		})
		svc := New(data)
		src := Source{
			Revision: func() string { return "r1" },
			Targets: func(context.Context) ([]Target, error) {
				return []Target{{Path: existing, FilmIDs: []string{"film-db"}, Title: "数据库影片", DVDID: "DEMO-DB"}}, nil
			},
		}
		if !svc.EnsureScan(src, false) {
			t.Fatal("scan did not start")
		}
		waitScan(t, svc)
		svc.Close()

		legacyPath := filepath.Join(media, "legacy.mp4")
		legacy := cacheFile{
			Version:   cacheVersion,
			UpdatedAt: "2026-01-01T00:00:00Z",
			Revision:  "legacy-r",
			Entries: map[string]*Entry{
				legacyPath: {
					Path: legacyPath, FilmIDs: []string{"film-legacy"}, Title: "旧 JSON",
					Result: Result{State: "ok", MissingCtts: true, HasBFrames: true, Risk: true},
				},
			},
		}
		raw, _ := json.Marshal(legacy)
		jsonPath := filepath.Join(data, legacyCacheFileName)
		if err := os.WriteFile(jsonPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		reopened := New(data)
		defer reopened.Close()
		snap := reopened.Snapshot(false, "")
		if snap.Summary.Total != 1 || snap.Items[0].Title != "数据库影片" || snap.Summary.Risky != 0 {
			t.Fatalf("database data was overwritten: %+v %+v", snap.Summary, snap.Items)
		}
		if _, err := os.Stat(jsonPath); err != nil {
			t.Fatalf("legacy file should remain when database already has data: %v", err)
		}
	})
}

func TestSQLiteCorruptDatabaseIsRebuiltWithoutRisk(t *testing.T) {
	data := t.TempDir()
	corruptPath := filepath.Join(data, cacheFileName)
	if err := os.WriteFile(corruptPath, []byte("this is not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := New(data)
	defer svc.Close()
	if snap := svc.Snapshot(false, ""); snap.Summary.Total != 0 || snap.Summary.Risky != 0 {
		t.Fatalf("corrupt cache must start empty without risk: %+v", snap.Summary)
	}
	if _, err := os.Stat(corruptPath + ".corrupt"); err != nil {
		t.Fatalf("corrupt database was not moved aside: %v", err)
	}

	media := t.TempDir()
	risky := writeFixture(t, media, "c.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	src := Source{
		Revision: func() string { return "r1" },
		Targets: func(context.Context) ([]Target, error) {
			return []Target{{Path: risky, FilmIDs: []string{"film-c"}, Title: "C", DVDID: "DEMO-C"}}, nil
		},
	}
	if !svc.EnsureScan(src, false) {
		t.Fatal("scan did not start after recovery")
	}
	waitScan(t, svc)
	if snap := svc.Snapshot(false, ""); snap.Summary.Total != 1 || snap.Summary.Risky != 1 {
		t.Fatalf("recovered scan = %+v", snap.Summary)
	}
	reloaded := New(data)
	defer reloaded.Close()
	if snap := reloaded.Snapshot(false, ""); snap.Summary.Total != 1 || snap.Summary.Risky != 1 {
		t.Fatalf("reloaded recovered cache = %+v", snap.Summary)
	}
}

func TestSQLiteSaveFailureKeepsOldDataAndDoesNotMarkSuccess(t *testing.T) {
	media := t.TempDir()
	data := t.TempDir()
	path := writeFixture(t, media, "v.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B"},
	})
	revision := "r1"
	src := Source{
		Revision: func() string { return revision },
		Targets: func(context.Context) ([]Target, error) {
			return []Target{{Path: path, FilmIDs: []string{"film-v"}, Title: "V", DVDID: "DEMO-V"}}, nil
		},
	}
	svc := New(data)
	defer svc.Close()
	if !svc.EnsureScan(src, false) {
		t.Fatal("initial scan did not start")
	}
	waitScan(t, svc)
	if snap := svc.Snapshot(false, ""); snap.Summary.Risky != 1 {
		t.Fatalf("expected risky cache: %+v", snap.Summary)
	}
	oldRevision := svc.revision
	oldUpdated := svc.updatedAt
	if oldRevision != "r1" || oldUpdated == "" {
		t.Fatalf("initial meta revision=%q updated=%q", oldRevision, oldUpdated)
	}

	// Force the next persist to fail by closing the store under the service.
	svc.store.close()
	if err := os.WriteFile(path, buildMP4(t, fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
		slices: []string{"I", "P", "B"},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	revision = "r2"
	if !svc.EnsureScan(src, false) {
		t.Fatal("revision change should start scan")
	}
	waitScan(t, svc)
	if status := svc.ScanStatus(); status.Error != "保存兼容性缓存失败" {
		t.Fatalf("scan status error = %q", status.Error)
	}
	if svc.scanned || svc.revision != oldRevision || svc.updatedAt != oldUpdated {
		t.Fatalf("failed persist must not mark success: scanned=%v revision=%q updated=%q",
			svc.scanned, svc.revision, svc.updatedAt)
	}
	if !svc.EnsureScan(src, false) {
		t.Fatal("failed persist should allow a retry on the next request")
	}
	waitScan(t, svc)
	svc.Close()

	// The previous complete snapshot is still intact on disk.
	reloaded := New(data)
	defer reloaded.Close()
	snap := reloaded.Snapshot(false, "")
	if snap.Summary.Total != 1 || snap.Summary.Risky != 1 || snap.UpdatedAt != oldUpdated {
		t.Fatalf("old snapshot was damaged: %+v updated=%q", snap.Summary, snap.UpdatedAt)
	}

	// Transaction rollback check: a forced write error leaves rows and meta
	// exactly as they were.
	st := newCompatStore(t.TempDir())
	defer st.close()
	entry := &Entry{
		Path: "/neutral/old.mp4", FilmIDs: []string{"film-1"}, Title: "old", DVDID: "DEMO-OLD",
		CheckedAt: "2026-01-01T00:00:00Z", Result: Result{State: "ok"},
	}
	if err := st.save(map[string]*Entry{entry.Path: entry}, "u1", "rev-1"); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	db := openCompatTestDB(t, st.path)
	if _, err := db.Exec(`CREATE TRIGGER fail_update BEFORE UPDATE ON entries BEGIN SELECT RAISE(ABORT, 'forced'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	updated := cloneEntry(entry)
	updated.Title = "new"
	if err := st.save(map[string]*Entry{updated.Path: updated}, "u2", "rev-2"); err == nil {
		t.Fatal("save should fail under trigger")
	}
	var title, updatedAt string
	if err := db.QueryRow(`SELECT title FROM entries WHERE path=?`, entry.Path).Scan(&title); err != nil || title != "old" {
		t.Fatalf("row after rollback title=%q err=%v", title, err)
	}
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='updated_at'`).Scan(&updatedAt); err != nil || updatedAt != "u1" {
		t.Fatalf("meta after rollback updated_at=%q err=%v", updatedAt, err)
	}
}
