package mediatime

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Synthetic seconds, with an intervening control and a directory deliberately
// earlier than the file. No film name or discovery order is evidence.
func TestUpgradeEvidenceMatrix(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "media")
	t.Setenv("JAVSP_REPAIR_ROOT", root)
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", root)
	index, e := openDB(filepath.Join(d, "media_index.db"), "rwc")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = index.Exec(`CREATE TABLE files(path TEXT,mtime_ns INTEGER,checked_at INTEGER,ok INTEGER);CREATE TABLE media(path TEXT,payload TEXT)`); e != nil {
		t.Fatal(e)
	}
	ledger, e := openDB(filepath.Join(d, "video-repair.sqlite3"), "rwc")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = ledger.Exec(`CREATE TABLE jobs(id TEXT,relative_name TEXT,root_id TEXT);CREATE TABLE commits(job_id TEXT,origin_relative_name TEXT,origin_root_id TEXT,phase TEXT,original_sha256 TEXT,output_sha256 TEXT,original_meta TEXT,created_at TEXT)`); e != nil {
		t.Fatal(e)
	}
	const sec = int64(time.Second)
	samples := []struct {
		name                   string
		birth, dir, seen, want int64
		source                 string
	}{
		{"batch-a", 1801, 1, 2000, 1801, "birth"}, {"control", 900, 890, 2000, 900, "birth"}, {"batch-b", 87000, 1, 96000, 87000, "birth"},
		{"directory", 10000, 500, 1900, 500, "legacy_dir"}, {"old-index", 10000, 300, 1900, 450, "legacy_mtime"}, {"new-index", 10000, 300, 1900, 300, "legacy_dir"}, {"conflict-index", 10000, 300, 1900, 300, "legacy_dir"}, {"shared", 10000, 100, 1900, 10000, "birth"}, {"late", 10000, 2000, 1900, 10000, "birth"}, {"chain", 10000, 100, 1900, 701, "legacy_original"}, {"foreign", 10000, 100, 1900, 10000, "birth"},
	}
	var history []History
	births := map[string]int64{}
	var paths []string
	for _, s := range samples {
		rel := filepath.Join(s.name, "main.mp4")
		p := canonical(put(t, filepath.Join(root, rel), s.name))
		paths = append(paths, p)
		births[p] = s.birth * sec
		births[filepath.Dir(p)] = s.dir * sec
		history = append(history, History{Query: Query{Paths: []string{p}}, Finished: time.Unix(s.seen, 0).UTC().Format(time.RFC3339)})
		switch s.name {
		case "shared":
			put(t, filepath.Join(filepath.Dir(p), "other.mp4"), "other")
		case "old-index", "new-index", "conflict-index":
			checked := 800
			if s.name == "new-index" {
				checked = 10001
			}
			if _, e = index.Exec(`INSERT INTO files VALUES(?,?,?,1)`, p, 450*sec, checked); e != nil {
				t.Fatal(e)
			}
			if s.name == "conflict-index" {
				if _, e = index.Exec(`INSERT INTO media VALUES(?,?)`, p, `{"mtime_ns":420000000000,"checked_at":800}`); e != nil {
					t.Fatal(e)
				}
			}
		case "chain", "foreign":
			if _, e = ledger.Exec(`INSERT INTO jobs VALUES(?,?,'')`, s.name, rel); e != nil {
				t.Fatal(e)
			}
			for i, content := range []string{"first", "chain"} {
				original := fmt.Sprintf("%x", sha256.Sum256([]byte([]string{"original", "first"}[i])))
				output := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
				raw := fmt.Sprintf(`{"btime_ns":%d}`, (701+int64(i))*sec)
				if _, e = ledger.Exec(`INSERT INTO commits VALUES(?,'','','cleaned',?,?,?,?)`, s.name, original, output, raw, time.Unix(8000+int64(i), 0).UTC().Format(time.RFC3339)); e != nil {
					t.Fatal(e)
				}
			}
		}
	}
	index.Close()
	ledger.Close()
	r := NewResolver(d)
	r.SetStatFunc(func(p string) (int64, bool) { return births[p], true })
	if e = r.Initialize(false, func() ([]History, error) { return history, nil }); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(d, "video-repair.sqlite3")); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(d, "media_index.db")); e != nil {
		t.Fatal(e)
	}
	cold := NewResolver(d)
	if e = cold.Initialize(true, nil); e != nil {
		t.Fatal(e)
	}
	db, e := cold.database()
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	rows, e := load(context.Background(), db, paths)
	if e != nil {
		t.Fatal(e)
	}
	for i, s := range samples {
		x := rows[paths[i]]
		if x.Source != s.source || x.NS != s.want*sec {
			t.Errorf("%s got %s %d", s.name, x.Source, x.NS)
		}
	}
}
