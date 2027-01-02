package mediatime

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
)

// FileProof comes from the existing repair lock and staging verification.
type FileProof struct {
	Dev, Ino    uint64
	Size, Mtime int64
	SHA         string
}

func verified(path string, proof FileProof) (identity, error) {
	id, e := inspect(path, nil)
	if e != nil || proof.Dev != 0 && proof.Dev != id.Dev || proof.Ino != 0 && proof.Ino != id.Ino || proof.Size != id.Size || proof.Mtime != id.Mtime {
		return identity{}, ErrUnavailable
	}
	if !id.strong() {
		if proof.SHA == "" {
			proof.SHA, e = digest(context.Background(), path, id)
			if e != nil {
				return identity{}, e
			}
		}
		id.SHA = proof.SHA
	}
	return id, nil
}
func (r *Resolver) Capture(path string, proof FileProof) (int64, error) {
	p := canonical(path)
	id, e := verified(p, proof)
	if e != nil {
		return 0, e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.start()
	db, e := r.database()
	if e != nil {
		return 0, e
	}
	defer db.Close()
	ctx := context.Background()
	rows, e := load(ctx, db, []string{p})
	if e != nil || rows[p].Op != "" {
		return 0, ErrUnavailable
	}
	if cur, e := inspect(p, nil); e != nil || !sameProbe(cur, id) {
		return 0, ErrUnavailable
	}
	x, e := bind(ctx, db, p, id, rows[p])
	if e != nil || x.NS <= 0 || !id.matches(x.Identity) {
		return 0, ErrUnavailable
	}
	r.last[p] = x
	r.invalidate()
	return id.Birth, nil
}
func sameProbe(a, b identity) bool { a.SHA = ""; b.SHA = ""; return a == b }
func (r *Resolver) Begin(path, candidate string, source, target FileProof) (string, error) {
	p := canonical(path)
	a, e := verified(p, source)
	if e != nil {
		return "", e
	}
	b, e := verified(candidate, target)
	if e != nil || a.Volume != b.Volume || a.Dev != b.Dev || a.matches(b.encode()) {
		return "", ErrUnavailable
	}
	var buf [16]byte
	if _, e = rand.Read(buf[:]); e != nil {
		return "", e
	}
	token := hex.EncodeToString(buf[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	db, e := r.database()
	if e != nil {
		return "", e
	}
	defer db.Close()
	ctx := context.Background()
	e = immediate(ctx, db, func(c *sql.Conn) error {
		rows, e := load(ctx, c, []string{p})
		if e != nil {
			return e
		}
		old := rows[p]
		if old.NS == 0 || old.Op != "" || !a.matches(old.Identity) {
			return ErrUnavailable
		}
		x := old
		x.Op = token
		x.Pending = b.encode()
		return save(ctx, c, old, x)
	})
	if e != nil {
		return "", e
	}
	r.invalidate()
	return token, nil
}
func (r *Resolver) Finish(path, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	db, e := r.database()
	if e != nil {
		return e
	}
	defer db.Close()
	return r.finish(db, canonical(path), token)
}
func (r *Resolver) finish(db *sql.DB, p, token string) error {
	ctx := context.Background()
	rows, e := load(ctx, db, []string{p})
	if e != nil {
		return e
	}
	old := rows[p]
	if token == "" || old.Op != token {
		return ErrUnavailable
	}
	id, e := inspect(p, nil)
	if e != nil {
		return e
	}
	if !id.strong() {
		id.SHA, e = digest(ctx, p, id)
		if e != nil {
			return e
		}
	}
	x := old
	if id.matches(old.Pending) {
		x.Identity = id.encode()
	} else if !id.matches(old.Identity) {
		return ErrUnavailable
	}
	x.Pending = ""
	x.Op = ""
	if e = immediate(ctx, db, func(c *sql.Conn) error { return save(ctx, c, old, x) }); e == nil {
		r.invalidate()
		r.last[p] = x
	}
	return e
}
func (r *Resolver) recoverPending(db *sql.DB) error {
	rows, e := readRows(context.Background(), db, "pending_op IS NOT NULL")
	if e != nil {
		return e
	}
	for p, x := range rows {
		if e := r.finish(db, p, x.Op); e != nil {
			log.Print("mediatime: unresolved handoff; retain backup and inspect official file")
		}
	}
	return nil
}
func (r *Resolver) Settled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.start()
	db, e := r.database()
	if e != nil {
		return false
	}
	defer db.Close()
	var count int
	return db.QueryRow(`SELECT count(*) FROM media_time_v2 WHERE pending_op IS NOT NULL OR legacy_evidence LIKE '%"Quarantine":true%'`).Scan(&count) == nil && count == 0
}

// Legacy paths are relative to the authenticated repair root, never a basename.
func official(root, rel string) string {
	if !filepath.IsAbs(root) || !filepath.IsLocal(rel) {
		return ""
	}
	p := canonical(filepath.Join(root, rel))
	if _, e := os.Lstat(p); e != nil && !os.IsNotExist(e) {
		return ""
	}
	return p
}
