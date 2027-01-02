package mediatime

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

type History struct {
	ID              string // audit only, never an inheritance key
	Query           Query
	Finished, Added string
	Files           map[string]string
	Malformed       bool
}
type evidence struct {
	Seen, End, Original, OriginalMtime, Index, Parent, Upper int64
	Weak, Confirmed, Conflict, Quarantine                    bool
	Identity, OriginalSHA, OutputSHA                         string
}
type audit struct {
	Old, Sources                                                         map[string]int
	Files, Orphans, FilmAliases, Conflicts, Weak, Malformed, Unrecovered int
}

func (r *Resolver) Initialize(seen bool, history func() ([]History, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.initialize(seen, history)
}
func (r *Resolver) initialize(seen bool, history func() ([]History, error)) error {
	r.started = true
	r.ready = false
	if r.dir == "" || seen && !r.Exists() {
		return ErrUnavailable
	}
	file := filepath.Join(r.dir, DurableFileName)
	access := "rwc"
	if seen {
		access = "rw"
	}
	db, e := openDB(file, access)
	if e != nil {
		return e
	}
	defer db.Close()
	var v int
	if e = db.QueryRow("PRAGMA user_version").Scan(&v); e != nil {
		return e
	}
	if v > 2 || v < 0 || seen && v != 2 {
		return ErrUnavailable
	}
	if v < 2 {
		var check string
		if err := db.QueryRow("PRAGMA quick_check").Scan(&check); err != nil || check != "ok" {
			return ErrUnavailable
		}
		var old int
		if e = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='media_creation_time'`).Scan(&old); e != nil {
			return e
		}
		if old > 0 && history == nil {
			return ErrUnavailable
		}
		if old > 0 {
			if e = backup(db, file+".v1.bak"); e != nil {
				return e
			}
		}
	}
	var mode string
	if e = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); e != nil || mode != "wal" {
		return ErrUnavailable
	}
	ctx := context.Background()
	r.layout = loadLayout(r.dir)
	if v < 2 {
		var films []History
		if history != nil {
			films, e = history()
			if e != nil {
				return e
			}
		}
		if e = r.migrate(ctx, db, v, films); e != nil {
			return e
		}
	}
	if history != nil || seen {
		if e = r.recoverPending(db); e != nil {
			return e
		}
		if v == 2 {
			if e = r.resumeLegacy(ctx, db); e != nil {
				return e
			}
		}
	}
	r.ready = true
	r.invalidate()
	return nil
}
func counts(db *sql.DB) (map[string]int, error) {
	out := map[string]int{}
	rs, e := db.Query(`SELECT source,count(*) FROM media_creation_time GROUP BY source`)
	if e != nil {
		return nil, e
	}
	defer rs.Close()
	for rs.Next() {
		var s string
		var n int
		if e = rs.Scan(&s, &n); e != nil {
			return nil, e
		}
		out[s] = n
	}
	return out, rs.Err()
}
func backup(db *sql.DB, path string) error {
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		f, e := os.CreateTemp(filepath.Dir(path), ".v1-*")
		if e != nil {
			return e
		}
		tmp := f.Name()
		f.Close()
		defer os.Remove(tmp)
		if _, e = db.Exec(`VACUUM INTO ?`, tmp); e != nil {
			return e
		}
		if e = os.Chmod(tmp, 0400); e != nil {
			return e
		}
		if e = os.Link(tmp, path); e != nil {
			return e
		}
	}
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() {
		return ErrUnavailable
	}
	copyDB, e := openDB(path, "ro")
	if e != nil {
		return e
	}
	defer copyDB.Close()
	var check string
	if e = copyDB.QueryRow("PRAGMA quick_check").Scan(&check); e != nil || check != "ok" {
		return ErrUnavailable
	}
	a, e := counts(db)
	if e != nil {
		return e
	}
	b, e := counts(copyDB)
	if e != nil || !reflect.DeepEqual(a, b) {
		return ErrUnavailable
	}
	return nil
}
func interval(s string) (int64, int64) {
	t, e := time.Parse(time.RFC3339Nano, s)
	if e != nil || t.UnixNano() <= 0 || !time.Unix(0, t.UnixNano()).Equal(t) {
		return 0, 0
	}
	unit := int64(1e9)
	if _, frac, ok := strings.Cut(s, "."); ok {
		for _, c := range frac {
			if c < '0' || c > '9' || unit == 1 {
				break
			}
			unit /= 10
		}
	}
	end := t.UnixNano() + unit - 1
	if end < t.UnixNano() {
		return 0, 0
	}
	return t.UnixNano(), end
}
func (ev *evidence) observe(s string, weak bool) {
	start, end := interval(s)
	if start > 0 && (ev.Seen == 0 || ev.Weak && !weak || weak == ev.Weak && start < ev.Seen) {
		ev.Seen, ev.End, ev.Weak = start, end, weak
	}
}
func decide(id identity, e evidence) (int64, string) {
	if e.Conflict {
		return id.stamp()
	}
	if e.Confirmed {
		if e.Original > 0 {
			return e.Original, "legacy_original"
		}
		if e.OriginalMtime > 0 {
			return e.OriginalMtime, "legacy_mtime"
		}
	} else if id.Birth == 0 || e.Seen == 0 || id.Birth <= e.End {
		return id.stamp()
	}
	if e.Index > 0 {
		return e.Index, "legacy_mtime"
	}
	if e.Parent > 0 && (e.Seen >= e.Parent && e.End < id.Birth || e.Confirmed && e.Upper >= e.Parent) {
		return e.Parent, "legacy_dir"
	}
	if e.Confirmed && e.Seen > 0 && e.Seen <= e.Upper {
		return e.Seen, "legacy_seen"
	}
	return id.stamp()
}
func unresolved(p string, e evidence) row {
	b, _ := json.Marshal(e)
	return row{Path: p, Identity: "legacy_unresolved", Tie: p, Source: "unknown", Evidence: string(b)}
}
func frozen(x row) evidence {
	var e evidence
	if json.Unmarshal([]byte(x.Evidence), &e) != nil {
		e.Quarantine = true
	}
	return e
}
func (r *Resolver) resumeLegacy(ctx context.Context, db *sql.DB) error {
	rows, err := readRows(ctx, db, "identity='legacy_unresolved'")
	if err != nil {
		return err
	}
	for p, old := range rows {
		if r.layout.path(p) != p {
			continue
		}
		id, err := inspect(p, r.stat)
		if err != nil {
			continue
		}
		ev := frozen(old)
		if !id.strong() || ev.OutputSHA != "" {
			sha, err := digestWithStat(ctx, p, id, r.stat)
			if err != nil {
				continue
			}
			id.SHA = sha
		}
		if now, err := inspect(p, r.stat); err != nil || !sameProbe(now, id) {
			continue
		}
		if _, err = bind(ctx, db, p, id, old); err != nil {
			return err
		}
	}
	return nil
}

// freezeCatalog never uses ID aliases to assign a time. They only reconcile v1 counts.
func (r *Resolver) freezeCatalog(films []History, a *audit) (map[string]evidence, map[string]bool, map[string]bool) {
	seenDirect := map[string]bool{}
	evs := map[string]evidence{}
	dirs := map[string]int{}
	dedicated := map[string]bool{}
	aliases := map[string]bool{}
	for _, film := range films {
		aliases[film.ID] = true
		if film.Malformed {
			a.Malformed++
		}
		direct := map[string]bool{}
		for _, raw := range append(append([]string(nil), film.Query.Paths...), film.Query.Inputs...) {
			direct[r.layout.path(raw)] = true
		}
		for _, group := range r.layout.groups(film.Query) {
			for _, p := range group {
				ev := evs[p]
				dir := filepath.Dir(p)
				if !seenDirect[p] && direct[p] {
					dirs[dir]++
					seenDirect[p] = true
				}
				ev.observe(film.Finished, !direct[p])
				ev.observe(film.Added, true)
				ev.observe(film.Files[p], !direct[p])
				evs[p] = ev
				if len(group) == 1 && (direct[p] || len(film.Query.Output) > 0) {
					dedicated[dir] = true
				}
			}
		}
	}
	for dir, n := range dirs {
		if n > 1 {
			delete(dedicated, dir)
		}
	}
	return evs, dedicated, aliases
}

func (r *Resolver) classifyArchive(db *sql.DB, evs map[string]evidence, aliases map[string]bool, legacy map[string]int64, a *audit) error {
	var old int
	if e := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='media_creation_time'").Scan(&old); e != nil {
		return e
	}
	if old > 0 {
		rs, e := db.Query("SELECT key,time_ns,source FROM media_creation_time")
		if e != nil {
			return e
		}
		defer rs.Close()
		for rs.Next() {
			var key, src string
			var ns int64
			if e = rs.Scan(&key, &ns, &src); e != nil {
				return e
			}
			if src != "first_seen" && src != "original" {
				src = "other"
			}
			a.Old[src]++
			if strings.HasPrefix(key, "film:") && aliases[strings.TrimPrefix(key, "film:")] {
				a.FilmAliases++
				continue
			}
			p := r.layout.path(strings.TrimPrefix(key, "file:"))
			if _, ok := evs[p]; !ok || !strings.HasPrefix(key, "file:") {
				a.Orphans++
				continue
			}
			if src == "original" && ns > 0 {
				if prior := legacy[p]; prior != 0 && prior != ns {
					a.Conflicts++
					legacy[p] = -1
				} else {
					legacy[p] = ns
				}
			}
		}
		if e = rs.Err(); e != nil {
			return e
		}
	}
	return nil
}

func (r *Resolver) migrate(ctx context.Context, db *sql.DB, version int, films []History) error {
	a := audit{Old: map[string]int{}, Sources: map[string]int{}}
	evs, dedicated, aliases := r.freezeCatalog(films, &a)
	legacy := map[string]int64{}
	if err := r.classifyArchive(db, evs, aliases, legacy, &a); err != nil {
		return err
	}
	var paths []string
	for p := range evs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	a.Files = len(paths)
	ids := r.probe(ctx, paths, r.stat)
	if e := r.repairs(ctx, evs, paths, ids); e != nil {
		return e
	}
	index := optionalDB(r.dir, "media_index.db")
	if index != nil {
		defer index.Close()
		if _, err := index.Exec("BEGIN"); err != nil {
			return err
		}
		defer index.Exec("ROLLBACK")
	}
	rows := make([]row, len(paths))
	before := make([]int64, len(paths))
	for i, p := range paths {
		id := ids[i]
		ev := evs[p]
		if ev.Confirmed && ev.Original == 0 && ev.OriginalMtime == 0 && legacy[p] > 0 && legacy[p] <= ev.Upper {
			ev.OriginalMtime = legacy[p]
		}
		if id == (identity{}) || ev.Quarantine {
			rows[i] = unresolved(p, ev)
			continue
		}
		if !id.strong() {
			sha, e := digestWithStat(ctx, p, id, r.stat)
			if e != nil {
				rows[i] = unresolved(p, ev)
				continue
			}
			id.SHA = sha
		}
		ev.Identity = id.encode()
		before[i], _ = id.stamp()
		if !ev.Conflict && (ev.Confirmed || id.Birth > ev.End && ev.Seen > 0) {
			ev.Index = oldIndex(index, p, id, &ev)
		}
		if ev.Confirmed || id.Birth > 0 && ev.Seen > 0 && id.Birth > ev.End {
			dir := filepath.Dir(p)
			if dedicated[dir] && !ev.Conflict {
				ev.Parent = r.parentBirth(p)
			}
			log.Printf("mediatime preview sample=%d confirmed=%t weak_seen=%t birth_ns=%d parent_ns=%d seen_ns=%d index_ns=%d", i+1, ev.Confirmed, ev.Weak, id.Birth, ev.Parent, ev.Seen, ev.Index)
		}
		x := fresh(p, id)
		x.NS, x.Source = decide(id, ev)
		if (ev.Confirmed || id.Birth > ev.End && ev.Seen > 0) && !strings.HasPrefix(x.Source, "legacy_") {
			a.Unrecovered++
		}
		evs[p] = ev
		rows[i] = x
	}
	check := r.probe(ctx, paths, r.stat)
	for i, p := range paths {
		if check[i] != ids[i] {
			rows[i] = unresolved(p, evs[p])
		}
		if evs[p].Weak {
			a.Weak++
		}
		if evs[p].Conflict || evs[p].Index < 0 {
			a.Conflicts++
		}
		a.Sources[rows[i].Source]++
	}
	preview(rows, before, a)
	return commitUpgrade(ctx, db, version, rows)
}

func commitUpgrade(ctx context.Context, db *sql.DB, version int, rows []row) error {
	return immediate(ctx, db, func(c *sql.Conn) error {
		var current int
		if e := c.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); e != nil || current != version {
			return ErrUnavailable
		}
		if _, e := c.ExecContext(ctx, schema); e != nil {
			return e
		}
		for _, x := range rows {
			if e := save(ctx, c, row{}, x); e != nil {
				return e
			}
		}
		var n int
		if e := c.QueryRowContext(ctx, "SELECT count(*) FROM media_time_v2").Scan(&n); e != nil || n != len(rows) {
			return ErrUnavailable
		}
		_, e := c.ExecContext(ctx, "PRAGMA user_version=2")
		return e
	})
}
func preview(rows []row, before []int64, a audit) {
	rank := func(ns []int64) []int {
		ids := make([]int, len(ns))
		for i := range ids {
			ids[i] = i
		}
		sort.SliceStable(ids, func(i, j int) bool { return ns[ids[i]] > ns[ids[j]] })
		out := make([]int, len(ns))
		for i, k := range ids {
			out[k] = i + 1
		}
		return out
	}
	after := make([]int64, len(rows))
	for i, x := range rows {
		after[i] = x.NS
	}
	old, newRank := rank(before), rank(after)
	for i, x := range rows {
		if x.Source != "birth" || old[i] != newRank[i] {
			log.Printf("mediatime preview sample=%d source=%s time_ns=%d current_rank=%d proposed_rank=%d", i+1, x.Source, x.NS, old[i], newRank[i])
		}
	}
	log.Printf("mediatime preview %+v", a)
}
