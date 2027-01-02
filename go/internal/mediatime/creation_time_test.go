package mediatime

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyDecision(t *testing.T) {
	for _, tc := range []struct {
		name        string
		e           evidence
		birth, want int64
		source      string
	}{
		{"early directory", evidence{Seen: 200, End: 200, Parent: 10}, 100, 100, "birth"},
		{"overlap", evidence{Seen: 100, End: 199, Parent: 10}, 199, 199, "birth"},
		{"late batch", evidence{Seen: 500, End: 500, Parent: 10}, 499, 499, "birth"},
		{"verified", evidence{Confirmed: true, Original: 125, OriginalMtime: 80}, 300, 125, "legacy_original"},
		{"verified no birth", evidence{Confirmed: true, OriginalMtime: 80}, 0, 80, "legacy_mtime"},
		{"single", evidence{Seen: 200, End: 200, Parent: 100}, 300, 100, "legacy_dir"},
		{"old index", evidence{Seen: 200, End: 200, Parent: 100, Index: 120}, 300, 120, "legacy_mtime"},
		{"shared", evidence{Seen: 200, End: 200}, 300, 300, "birth"},
		{"late dir", evidence{Seen: 200, End: 200, Parent: 201}, 300, 300, "birth"},
		{"confirmed only", evidence{Confirmed: true, Upper: 250, Seen: 200, End: 200}, 300, 200, "legacy_seen"},
		{"weak", evidence{Seen: 200, End: 200, Parent: 10}, 0, 400, "mtime_snapshot"},
		{"conflict", evidence{Conflict: true, Confirmed: true, Original: 20}, 300, 300, "birth"}} {
		t.Run(tc.name, func(t *testing.T) {
			ns, s := decide(identity{Birth: tc.birth, Mtime: 400}, tc.e)
			if ns != tc.want || s != tc.source {
				t.Fatalf("%d %s", ns, s)
			}
		})
	}
}
func TestMigrationBackupCountsFrozenRetry(t *testing.T) {
	dir := t.TempDir()
	p := put(t, filepath.Join(dir, "single", "a.mp4"), "video")
	missing := filepath.Join(dir, "late", "x.mp4")
	file := filepath.Join(dir, DurableFileName)
	db, e := openDB(file, "rwc")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(`CREATE TABLE media_creation_time(key TEXT PRIMARY KEY,time_ns INTEGER,source TEXT)`); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e = immediate(ctx, db, func(c *sql.Conn) error {
		if _, e := c.ExecContext(ctx, `INSERT INTO media_creation_time VALUES(?,1,'first_seen'),('file:/mapped/single/a.mp4',2,'first_seen'),('film:alias',3,'first_seen'),('file:/orphan.mp4',4,'original')`, "file:"+p); e != nil {
			return e
		}
		for i := 0; i < 452; i++ {
			if _, e := c.ExecContext(ctx, `INSERT INTO media_creation_time VALUES('film:'||?,1,'first_seen')`, i); e != nil {
				return e
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	db.Close()
	t.Setenv("JAVSP_FNOS_PATH_MAP", dir+"=/mapped")
	r := NewResolver(dir)
	r.SetStatFunc(func(path string) (int64, bool) {
		if filepath.Ext(path) == ".mp4" {
			return 300000000000, true
		}
		return 100000000000, true
	})
	snapshot := func() ([]History, error) {
		return []History{{ID: "alias", Query: Query{Paths: []string{p}}, Added: "1970-01-01T00:03:20Z"}, {ID: "duplicate", Query: Query{Paths: []string{"/mapped/single/a.mp4"}}}, {Query: Query{Paths: []string{missing}}}, {Malformed: true}}, nil
	}
	if e = r.Initialize(false, func() ([]History, error) { return nil, errors.New("injected") }); e == nil {
		t.Fatal("swallowed error")
	}
	if e = r.Initialize(false, snapshot); e != nil {
		t.Fatal(e)
	}
	if e = r.Initialize(true, func() ([]History, error) { t.Fatal("second migration"); return nil, nil }); e != nil {
		t.Fatal(e)
	}
	db, e = r.database()
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	rows, e := readRows(ctx, db, "1")
	if e != nil || len(rows) != 2 || rows[canonical(p)].Source != "legacy_dir" || rows[canonical(missing)].Identity != "legacy_unresolved" {
		t.Fatal(rows, e)
	}
	backup, e := openDB(file+".v1.bak", "ro")
	if e != nil {
		t.Fatal(e)
	}
	defer backup.Close()
	counts, e := counts(backup)
	if e != nil || counts["first_seen"] != 455 {
		t.Fatal(counts, e)
	}
	put(t, missing, "late")
	if k := r.Resolve(nil, []string{missing}); k.NS != 300000000000 {
		t.Fatal(k)
	}
	if e = os.Remove(p); e != nil {
		t.Fatal(e)
	}
	if k := r.Resolve(nil, []string{p}); k.NS != 100000000000 {
		t.Fatal(k)
	}
}
func TestVersionAndTransactionalRollback(t *testing.T) {
	dir := t.TempDir()
	db, e := openDB(filepath.Join(dir, DurableFileName), "rwc")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := context.Background()
	e = commitUpgrade(ctx, db, 0, []row{{Path: "valid", Source: "unknown"}, {Path: "bad", Source: "bad"}})
	if e == nil {
		t.Fatal("invalid source accepted")
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='media_time_v2'").Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	if _, e = db.Exec("PRAGMA user_version=3"); e != nil {
		t.Fatal(e)
	}
	if NewResolver(dir).Initialize(false, nil) == nil {
		t.Fatal("accepted future version")
	}
}
