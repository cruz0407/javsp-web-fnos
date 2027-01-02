package mediatime

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func optionalDB(dir, name string) *sql.DB {
	p := filepath.Join(dir, name)
	if _, e := os.Stat(p); e != nil {
		return nil
	}
	db, _ := openDB(p, "ro")
	return db
}
func (r *Resolver) parentBirth(path string) int64 {
	dir := filepath.Dir(path)
	if dir == filepath.Dir(dir) || dir == canonical(r.dir) {
		return 0
	}
	for _, root := range r.layout.Roots {
		if dir == root {
			return 0
		}
	}
	for _, m := range r.layout.Maps {
		if dir == canonical(m.Target) {
			return 0
		}
	}
	f, e := openTrusted(dir)
	if e != nil {
		return 0
	}
	defer f.Close()
	entries, e := f.ReadDir(-1)
	if e != nil {
		return 0
	}
	found := false
	for _, item := range entries {
		if item.Type()&os.ModeSymlink != 0 {
			return 0
		}
		if item.IsDir() && !strings.HasPrefix(item.Name(), ".javsp") {
			switch strings.ToLower(item.Name()) {
			case "extrafanart", ".actors", "extrathumbs":
			default:
				return 0
			}
		}
		if video(item.Name()) {
			if canonical(filepath.Join(dir, item.Name())) != path {
				return 0
			}
			found = true
		}
	}
	if !found {
		return 0
	}
	if r.stat != nil {
		ns, _ := r.stat(dir)
		return ns
	}
	id, e := platform(f)
	if e != nil {
		return 0
	}
	return id.Birth
}
func oldIndex(db *sql.DB, p string, id identity, ev *evidence) int64 {
	if db == nil || ev.Conflict {
		return 0
	}
	bound := id.Birth
	if ev.Confirmed && ev.Upper > 0 {
		bound = ev.Upper
	}
	var value int64
	add := func(ns, checked int64) {
		if checked <= 0 || checked > bound/1e9-1 {
			return
		}
		ev.observe(time.Unix(checked, 0).UTC().Format(time.RFC3339), false)
		if ns <= 0 || ns == id.Mtime || ns >= time.Unix(checked+1, 0).UnixNano() {
			return
		}
		if value != 0 && value != ns {
			value = -1
		} else {
			value = ns
		}
	}
	var ns, checked int64
	if db.QueryRow(`SELECT mtime_ns,checked_at FROM files WHERE path=? AND ok=1`, p).Scan(&ns, &checked) == nil {
		add(ns, checked)
	}
	var raw string
	var m struct {
		Mtime   int64 `json:"mtime_ns"`
		Checked int64 `json:"checked_at"`
	}
	if db.QueryRow(`SELECT payload FROM media WHERE path=?`, p).Scan(&raw) == nil && json.Unmarshal([]byte(raw), &m) == nil {
		add(m.Mtime, m.Checked)
	}
	return value
}

type commit struct {
	phase, original, output, raw string
	upper                        int64
}

func (r *Resolver) repairs(ctx context.Context, evs map[string]evidence, paths []string, ids []identity) error {
	if len(paths) == 0 {
		return nil
	}
	db := optionalDB(r.dir, "video-repair.sqlite3")
	if db == nil {
		return nil
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='commits'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	rs, e := db.Query(`SELECT coalesce(nullif(c.origin_relative_name,''),j.relative_name),coalesce(nullif(c.origin_root_id,''),j.root_id),c.phase,c.original_sha256,c.output_sha256,c.original_meta,c.created_at FROM commits c JOIN jobs j ON j.id=c.job_id ORDER BY c.created_at DESC`)
	if e != nil {
		return e
	}
	defer rs.Close()
	byPath := map[string][]commit{}
	for rs.Next() {
		var rel, rootID, created string
		var c commit
		if e = rs.Scan(&rel, &rootID, &c.phase, &c.original, &c.output, &c.raw, &created); e != nil {
			return e
		}
		c.upper, _ = interval(created)
		if !filepath.IsLocal(rel) || c.phase == "prepared" || c.phase == "backup_ready" {
			continue
		}
		for _, p := range paths {
			if !strings.HasSuffix(p, string(filepath.Separator)+canonical(rel)) {
				continue
			}
			root := strings.TrimSuffix(p, canonical(rel))
			if official(root, rel) != p {
				continue
			}
			trusted := canonical(root) == canonical(os.Getenv("JAVSP_REPAIR_ROOT"))
			for _, configured := range r.layout.Roots {
				if canonical(root) == configured {
					trusted = true
					break
				}
			}
			if f, err := openTrusted(root); err == nil {
				id, err := platform(f)
				f.Close()
				trusted = trusted || err == nil && rootID == fmt.Sprintf("dev:%d:ino:%d", id.Dev, id.Ino)
			}
			if trusted {
				byPath[p] = append(byPath[p], c)
			} else if c.phase == "replace_intent" || c.phase == "restore_intent" {
				ev := evs[p]
				ev.Quarantine = true
				evs[p] = ev
			}
		}
	}
	if e = rs.Err(); e != nil {
		return e
	}
	for i, p := range paths {
		chain := byPath[p]
		if len(chain) == 0 {
			continue
		}
		ev := evs[p]
		sha, err := digestWithStat(ctx, p, ids[i], r.stat)
	chainLoop:
		for _, c := range chain {
			if ev.Confirmed && c.output != sha {
				continue
			}
			switch c.phase {
			case "replace_intent", "restore_intent":
				if err != nil || sha == "" || sha != c.original && sha != c.output {
					ev.Quarantine = true
					ev.OriginalSHA = c.original
					ev.OutputSHA = c.output
					ev.Upper = c.upper
					var meta struct {
						Birth int64 `json:"btime_ns"`
						Mtime int64 `json:"mtime_ns"`
					}
					if json.Unmarshal([]byte(c.raw), &meta) == nil {
						ev.Original, ev.OriginalMtime = meta.Birth, meta.Mtime
					}
					break chainLoop
				}
				if c.phase == "replace_intent" && sha == c.original {
					continue
				}
			case "installed", "verified_installed", "cleanup_intent", "cleaned", "rolled_back":
				if err == nil && !ev.Confirmed && len(c.output) == 64 && sha != c.output && !(c.phase == "rolled_back" && sha == c.original) {
					ev.Conflict = true
					continue
				}
			default:
				continue
			}
			if len(c.original) != 64 || len(c.output) != 64 || ev.Conflict {
				continue
			}
			if err == nil && sha != c.output && !(sha == c.original && (c.phase == "rolled_back" || c.phase == "restore_intent")) {
				continue
			}
			if !ev.Confirmed {
				ev.OriginalSHA = c.original
				ev.OutputSHA = c.output
			}
			ev.Confirmed = err == nil
			ev.Upper = c.upper
			sha = c.original
			ev.Original, ev.OriginalMtime = 0, 0
			var meta struct {
				Birth int64 `json:"btime_ns"`
				Mtime int64 `json:"mtime_ns"`
			}
			if json.Unmarshal([]byte(c.raw), &meta) == nil {
				if meta.Birth > 0 && meta.Birth <= c.upper {
					ev.Original = meta.Birth
				}
				if meta.Mtime > 0 {
					ev.OriginalMtime = meta.Mtime
				}
			}
			if err != nil {
				break
			}
		}
		evs[p] = ev
	}
	return nil
}
