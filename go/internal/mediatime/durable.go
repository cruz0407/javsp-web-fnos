package mediatime

import (
	"context"
	"database/sql"
	"errors"
	"log"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const DurableFileName = "media_creation_time.sqlite3"
const schema = `CREATE TABLE media_time_v2(
 path TEXT PRIMARY KEY NOT NULL, identity TEXT NOT NULL,time_ns INTEGER CHECK(time_ns>0),
 source TEXT NOT NULL CHECK(source IN ('birth','mtime_snapshot','legacy_original','legacy_mtime','legacy_dir','legacy_seen','unknown')),
 tie TEXT NOT NULL,pending_identity TEXT,pending_op TEXT,legacy_evidence TEXT,
 CHECK((pending_identity IS NULL)=(pending_op IS NULL)),CHECK((time_ns IS NULL)=(source='unknown')),
 CHECK(legacy_evidence IS NULL OR identity='legacy_unresolved'));
 CREATE INDEX media_time_identity ON media_time_v2(identity);`

var ErrUnavailable = errors.New("media time unavailable or identity changed")

type row struct {
	Path, Identity                     string
	NS                                 int64
	Source, Tie, Pending, Op, Evidence string
}

func (x row) key() Key {
	if x.NS <= 0 {
		return Key{}
	}
	return Key{true, x.NS, x.Tie}
}
func fresh(p string, id identity) row {
	ns, src := id.stamp()
	return row{Path: p, Identity: id.encode(), Tie: p, NS: ns, Source: src}
}
func openDB(path, mode string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if filepath.VolumeName(path) != "" {
		u.Path = "/" + u.Path
	}
	db, e := sql.Open("sqlite", u.String()+"?mode="+mode+"&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
func (r *Resolver) database() (*sql.DB, error) {
	if !r.ready || r.dir == "" {
		return nil, ErrUnavailable
	}
	db, e := openDB(filepath.Join(r.dir, DurableFileName), "rw")
	if e != nil {
		return nil, e
	}
	var v int
	if db.QueryRow("PRAGMA user_version").Scan(&v) != nil || v != 2 {
		db.Close()
		return nil, ErrUnavailable
	}
	return db, nil
}
func immediate(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) error {
	c, e := db.Conn(ctx)
	if e != nil {
		return e
	}
	defer c.Close()
	if _, e = c.ExecContext(ctx, "BEGIN IMMEDIATE"); e != nil {
		return e
	}
	if e = fn(c); e == nil {
		_, e = c.ExecContext(ctx, "COMMIT")
	}
	if e != nil {
		_, _ = c.ExecContext(context.Background(), "ROLLBACK")
	}
	return e
}

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readRows(ctx context.Context, c reader, where string, args ...any) (map[string]row, error) {
	rs, e := c.QueryContext(ctx, `SELECT path,identity,coalesce(time_ns,0),source,tie,coalesce(pending_identity,''),coalesce(pending_op,''),coalesce(legacy_evidence,'') FROM media_time_v2 WHERE `+where, args...)
	if e != nil {
		return nil, e
	}
	defer rs.Close()
	m := map[string]row{}
	for rs.Next() {
		var x row
		if e = rs.Scan(&x.Path, &x.Identity, &x.NS, &x.Source, &x.Tie, &x.Pending, &x.Op, &x.Evidence); e != nil {
			return nil, e
		}
		m[x.Path] = x
	}
	return m, rs.Err()
}
func load(ctx context.Context, c reader, paths []string) (map[string]row, error) {
	m := map[string]row{}
	for len(paths) > 0 {
		n := min(len(paths), 500)
		args := make([]any, n)
		for i, p := range paths[:n] {
			args[i] = p
		}
		batch, e := readRows(ctx, c, "path IN (?"+strings.Repeat(",?", n-1)+")", args...)
		if e != nil {
			return nil, e
		}
		for p, x := range batch {
			m[p] = x
		}
		paths = paths[n:]
	}
	return m, nil
}

// Caller holds BEGIN IMMEDIATE. Compare the complete observed state, including pending tokens.
func save(ctx context.Context, c *sql.Conn, old, x row) error {
	if old.Path != "" {
		res, e := c.ExecContext(ctx, `DELETE FROM media_time_v2 WHERE path=? AND identity=? AND coalesce(pending_op,'')=? AND coalesce(time_ns,0)=? AND tie=?`, old.Path, old.Identity, old.Op, old.NS, old.Tie)
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrUnavailable
		}
	}
	_, e := c.ExecContext(ctx, `INSERT INTO media_time_v2 VALUES(?,?,nullif(?,0),?,?,nullif(?,''),nullif(?,''),nullif(?,''))`, x.Path, x.Identity, x.NS, x.Source, x.Tie, x.Pending, x.Op, x.Evidence)
	return e
}
func bind(ctx context.Context, db *sql.DB, p string, id identity, old row) (row, error) {
	if old.Op != "" {
		if id.matches(old.Pending) || id.matches(old.Identity) {
			return old, nil
		}
		return row{}, ErrUnavailable
	}
	x := fresh(p, id)
	if old.Identity == "legacy_unresolved" {
		ev := frozen(old)
		if ev.OutputSHA != "" && id.SHA == "" {
			return old, nil
		}
		if id.SHA != "" && (ev.OutputSHA == id.SHA || ev.OriginalSHA == id.SHA) {
			ev.Confirmed = true
			ev.Quarantine = false
		}
		if ev.Quarantine {
			return old, nil
		}
		if ev.Confirmed && ev.OutputSHA == id.SHA && id.SHA != "" || id.matches(ev.Identity) {
			x.NS, x.Source = decide(id, ev)
		} else {
			log.Print("mediatime: legacy path returned without verified continuity; using current generation")
		}
	} else if id.matches(old.Identity) && old.NS > 0 {
		x = old
		x.Identity = id.encode()
		if x == old {
			return old, nil
		}
	} else if old.Path == "" && id.strong() && id.Links == 1 {
		rows, e := readRows(ctx, db, "identity=?", id.encode())
		if e != nil {
			return row{}, e
		}
		if len(rows) == 1 {
			for path, prev := range rows {
				if _, e = os.Lstat(path); os.IsNotExist(e) && prev.Op == "" {
					x = prev
					x.Path = p
					old = prev
				}
			}
		}
	}
	if x.NS == 0 && old.NS > 0 {
		return old, nil
	}
	return x, immediate(ctx, db, func(c *sql.Conn) error { return save(ctx, c, old, x) })
}
