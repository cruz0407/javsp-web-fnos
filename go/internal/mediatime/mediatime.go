// Package mediatime owns the only creation-order binding and comparator.
package mediatime

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"time"
)

const CacheTTL = 30 * time.Second
const cacheLimit = 8192

type Key struct {
	Known bool
	NS    int64
	Tie   string
}

func Less(a, b Key, idA, idB string, ascending bool) bool {
	if a.Known != b.Known {
		return a.Known
	}
	if a.Known && a.NS != b.NS {
		return (a.NS < b.NS) == ascending
	}
	if a.Tie != b.Tie {
		return a.Tie < b.Tie
	}
	return idA < idB
}

type StatFunc func(string) (int64, bool)
type observation struct {
	id      identity
	expires time.Time
}
type Resolver struct {
	mu             sync.Mutex
	dir            string
	ready, started bool
	version        int
	layout         layout
	stat           StatFunc
	cache          map[string]observation
	last           map[string]row
	slots          chan struct{}
	queue          map[string]identity
	hashing        string
	running        bool
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
}

func NewResolver(dir string) *Resolver {
	ctx, cancel := context.WithCancel(context.Background())
	return &Resolver{dir: dir, slots: make(chan struct{}, 8), last: map[string]row{}, queue: map[string]identity{}, cache: map[string]observation{}, ctx: ctx, cancel: cancel}
}
func (r *Resolver) Close() {
	r.mu.Lock()
	r.ready = false
	r.started = true
	r.cancel()
	r.mu.Unlock()
	r.wg.Wait()
}
func (r *Resolver) SetStatFunc(fn StatFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stat = fn
	r.invalidate()
}
func (r *Resolver) Invalidate()  { r.mu.Lock(); defer r.mu.Unlock(); r.invalidate() }
func (r *Resolver) invalidate()  { clear(r.cache); r.version++ }
func (r *Resolver) Version() int { r.mu.Lock(); defer r.mu.Unlock(); return r.version }
func (r *Resolver) start() {
	if !r.started {
		if e := r.initialize(false, nil); e != nil {
			log.Print("mediatime: unavailable; restore validated database before repair")
		}
	}
}
func (r *Resolver) Resolve(ctx context.Context, paths []string) Key {
	return r.ResolveQueries(ctx, []Query{{Paths: paths}})[0]
}
func (r *Resolver) ResolveQueries(ctx context.Context, qs []Query) []Key {
	keys, _ := r.Snapshot(ctx, qs)
	return keys
}
func choose(groups [][][]string, rows map[string]row) []Key {
	out := make([]Key, len(groups))
	for i, roles := range groups {
		for _, role := range roles {
			var best row
			for _, p := range role {
				x := rows[p]
				if x.NS > 0 && (best.Path == "" || x.Tie < best.Tie) {
					best = x
				}
			}
			if best.Path != "" {
				out[i] = best.key()
				break
			}
		}
	}
	return out
}

// Snapshot pins one committed key array and revision for ranking, cache and ETag.
func (r *Resolver) Snapshot(ctx context.Context, qs []Query) ([]Key, int) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, CacheTTL)
	defer cancel()
	for {
		l := loadLayout(r.dir)
		groups := make([][][]string, len(qs))
		seen := map[string]bool{}
		var paths []string
		for i, q := range qs {
			groups[i] = l.groups(q)
			for _, role := range groups[i] {
				for _, p := range role {
					if !seen[p] {
						paths = append(paths, p)
						seen[p] = true
					}
				}
			}
		}
		sort.Strings(paths)
		r.mu.Lock()
		r.start()
		if !r.ready {
			keys, v := choose(groups, r.last), r.version
			r.mu.Unlock()
			return keys, v
		}
		if !reflect.DeepEqual(l, r.layout) {
			r.layout = l
			r.invalidate()
		}
		v, stat := r.version, r.stat
		now := time.Now()
		ids := make(map[string]identity, len(paths))
		var missing []string
		for _, p := range paths {
			if x, ok := r.cache[p]; ok && now.Before(x.expires) {
				ids[p] = x.id
			} else {
				missing = append(missing, p)
			}
		}
		r.mu.Unlock()
		found := r.probe(ctx, missing, stat)
		layoutChanged := len(missing) > 0 && !reflect.DeepEqual(l, loadLayout(r.dir))
		r.mu.Lock()
		if ctx.Err() != nil {
			keys := choose(groups, r.last)
			v = r.version
			r.mu.Unlock()
			return keys, v
		}
		if r.version != v || layoutChanged {
			r.mu.Unlock()
			continue
		}
		keys := r.resolveLocked(ctx, paths, groups, ids, missing, found, now)
		v = r.version
		r.mu.Unlock()
		return keys, v
	}
}
func (r *Resolver) probe(ctx context.Context, paths []string, stat StatFunc) []identity {
	out := make([]identity, len(paths))
	if len(paths) == 0 {
		return out
	}
	var wg sync.WaitGroup
	work := make(chan int)
	for n := 0; n < min(8, len(paths)); n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				select {
				case r.slots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				id, e := inspect(paths[i], stat)
				<-r.slots
				if e == nil {
					out[i] = id
				}
			}
		}()
	}
	for i := range paths {
		select {
		case work <- i:
		case <-ctx.Done():
			close(work)
			return nil
		}
	}
	close(work)
	// A blocked NAS syscall cannot be cancelled; it retains a slot, not the request.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-ctx.Done():
		return nil
	case <-done:
		return out
	}
}
func (r *Resolver) resolveLocked(ctx context.Context, paths []string, groups [][][]string, ids map[string]identity, missing []string, found []identity, now time.Time) []Key {
	if len(paths) == 0 {
		return make([]Key, len(groups))
	}
	db, e := r.database()
	if e != nil {
		log.Print("mediatime: using last committed snapshot")
		return choose(groups, r.last)
	}
	defer db.Close()
	rows, e := load(ctx, db, paths)
	if e != nil {
		return choose(groups, r.last)
	}
	for i, p := range missing {
		if found[i] != (identity{}) {
			ids[p] = found[i]
		}
	}
	changed := false
	for _, p := range paths {
		if ctx.Err() != nil {
			if changed {
				r.invalidate()
			}
			return choose(groups, r.last)
		}
		id, ok := ids[p]
		if !ok {
			continue
		}
		old := rows[p]
		if old.Identity == "legacy_unresolved" && frozen(old).OutputSHA != "" {
			r.enqueue(p, id)
			continue
		}
		if !id.strong() {
			prior := decode(old.Identity)
			if prior.SHA != "" && prior.Mtime == id.Mtime && prior.Size == id.Size && prior.Volume == id.Volume && prior.Ino == id.Ino && prior.Birth == id.Birth {
				id.SHA = prior.SHA
			} else {
				if old.Op != "" {
					pending := decode(old.Pending)
					if pending.Ino != id.Ino || pending.Volume != id.Volume || pending.Size != id.Size || pending.Mtime != id.Mtime {
						delete(rows, p)
					}
					continue
				}
				r.enqueue(p, id)
				continue
			}
		}
		if id.encode() == old.Identity && old.Op == "" && old.NS > 0 {
			continue
		}
		if actual, err := inspect(p, r.stat); err != nil || actual != ids[p] {
			delete(ids, p)
			continue
		}
		x, err := bind(ctx, db, p, id, old)
		if err != nil {
			if old.Op != "" {
				delete(rows, p)
			} else if latest, readErr := load(ctx, db, []string{p}); readErr == nil {
				rows[p] = latest[p]
			}
			delete(ids, p)
			log.Print("mediatime: binding conflict or pending identity mismatch")
			continue
		}
		if x != old {
			changed = true
			rows[p] = x
		}
	}
	if changed {
		r.invalidate()
	}
	for _, p := range missing {
		if id, ok := ids[p]; ok {
			if len(r.cache) >= cacheLimit {
				clear(r.cache)
			}
			r.cache[p] = observation{id, now.Add(CacheTTL)}
		}
	}
	for _, p := range paths {
		if r.last[p] != rows[p] && !changed {
			r.version++
			changed = true
		}
		if rows[p].Path != "" {
			r.last[p] = rows[p]
		} else {
			delete(r.last, p)
		}
	}
	return choose(groups, rows)
}
func (r *Resolver) enqueue(p string, id identity) {
	if r.ctx.Err() != nil || p == r.hashing {
		return
	}
	r.queue[p] = id
	if r.running {
		return
	}
	r.running = true
	r.wg.Add(1)
	go r.hashWorker()
}
func (r *Resolver) hashWorker() {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		r.hashing = ""
		if len(r.queue) == 0 || r.ctx.Err() != nil {
			r.running = false
			r.mu.Unlock()
			return
		}
		var p string
		var id identity
		for p, id = range r.queue {
			break
		}
		delete(r.queue, p)
		r.hashing = p
		stat := r.stat
		r.mu.Unlock()
		sha, e := digestWithStat(r.ctx, p, id, stat)
		if e != nil {
			continue
		}
		r.mu.Lock()
		if current, e := inspect(p, r.stat); e == nil && current == id && r.ctx.Err() == nil && r.layout.path(p) == p {
			if db, e := r.database(); e == nil {
				if rows, e := load(r.ctx, db, []string{p}); e == nil && rows[p].Op == "" {
					id.SHA = sha
					if x, e := bind(r.ctx, db, p, id, rows[p]); e == nil && x != rows[p] {
						r.last[p] = x
						r.invalidate()
					}
				}
				db.Close()
			}
		}
		r.mu.Unlock()
	}
}

// A missing file after successful setup must never silently recreate v2.
func (r *Resolver) Exists() bool {
	_, e := os.Stat(filepath.Join(r.dir, DurableFileName))
	return e == nil
}
