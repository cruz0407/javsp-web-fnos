package httpsrv

import (
	"errors"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Directory-level availability cache for the overview read path (item 189 B10).
//
// Python (javsp_web/library.py::_available_local_items / _missing_range) probes
// every judged video path on every request. A 10k film library therefore costs
// 10k os.stat calls per request; on a NAS at ~0.2-0.5 ms per stat the
// availability pass alone takes seconds. Go keeps the exact same availability
// semantics but answers the verdicts from a directory snapshot:
//
//   - a directory is validated with one stat per request and its verdicts are
//     reused while its signature (mtime/ctime/size/inode/device) is unchanged;
//   - a signature move (entry added, removed, renamed or replaced inside the
//     directory) refreshes that directory's verdicts on the very next request:
//     there is no TTL, so an external deletion is still immediate;
//   - a catalog/media revision change (the collection signature) drops every
//     snapshot and re-stats;
//   - a stat error that is not ENOENT is never a deletion, and a directory
//     that cannot be stat'ed (permissions, unmounted parent, vanished folder)
//     falls back to per-path stats;
//   - directories that hold a single judged path keep the plain per-path stat,
//     because a snapshot would cost one extra syscall without saving any.
//
// Python is untouched, so parity (same films, deletions visible on the next
// request, identical payload bytes) is preserved.
const (
	// statDirCacheMaxDirs / statDirCacheMaxPaths bound the snapshot cache.
	statDirCacheMaxDirs  = 16384
	statDirCacheMaxPaths = 400000

	// Diagnostics-only switches. Their defaults are the production behaviour
	// (snapshot cache on, no artificial delay); the CI performance harness
	// sets them to measure cache-off/on and the NAS-style 0.2 ms/stat cost on
	// the same runner, binary and fixture.
	statCacheSwitchEnv = "JAVSP_LIBRARY_STAT_CACHE"
	statLatencyEnv     = "JAVSP_LIBRARY_STAT_LATENCY_MS"
)

// dirSignature identifies one observed state of a directory. A snapshot is
// only reused while the signature is unchanged; creating, removing, renaming
// or replacing an entry inside the directory moves the directory mtime/ctime.
type dirSignature struct {
	mtimeNs int64
	ctimeNs int64
	size    int64
	ino     uint64
	dev     uint64
}

// statDirEntry is the snapshot of one directory: the signature it was taken
// at plus the availability verdicts for the paths inside it.
type statDirEntry struct {
	sig dirSignature

	mu       sync.Mutex
	verdicts map[string]bool // normalised path -> "stat reports ENOENT"
}

func (e *statDirEntry) lookup(path string) (bool, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	verdict, ok := e.verdicts[path]
	return verdict, ok
}

// record keeps a verdict for a path first seen under this signature.
func (e *statDirEntry) record(path string, verdict bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.verdicts[path]; exists {
		return false
	}
	e.verdicts[path] = verdict
	return true
}

func (e *statDirEntry) paths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.verdicts))
	for path := range e.verdicts {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

// statDirCache owns the snapshots and the diagnostics counters.
type statDirCache struct {
	disabled bool
	latency  time.Duration

	mu       sync.Mutex
	revision string
	dirs     map[string]*statDirEntry
	paths    int

	pathProbes    atomic.Int64
	dirProbes     atomic.Int64
	reuses        atomic.Int64
	refreshes     atomic.Int64
	fallbacks     atomic.Int64
	revisionDrops atomic.Int64
}

func newStatDirCache() *statDirCache {
	cache := &statDirCache{dirs: map[string]*statDirEntry{}}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(statCacheSwitchEnv))) {
	case "0", "off", "false", "no":
		cache.disabled = true
	}
	if raw := strings.TrimSpace(os.Getenv(statLatencyEnv)); raw != "" {
		if ms, err := strconv.ParseFloat(raw, 64); err == nil && ms > 0 {
			cache.latency = time.Duration(ms * float64(time.Millisecond))
		}
	}
	return cache
}

// reset drops every snapshot (used on a revision change and by
// ClearLibraryCaches).
func (c *statDirCache) reset() {
	c.mu.Lock()
	c.revision = ""
	c.dirs = map[string]*statDirEntry{}
	c.paths = 0
	c.mu.Unlock()
}

// snapshot returns the stored snapshot for dir when it belongs to revision.
func (c *statDirCache) snapshot(revision, dir string) *statDirEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revision != revision {
		// Catalog or media revision changed (scrape, copy, manual delete):
		// re-stat instead of trusting verdicts from the previous revision.
		c.revision = revision
		c.dirs = map[string]*statDirEntry{}
		c.paths = 0
		c.revisionDrops.Add(1)
		return nil
	}
	return c.dirs[dir]
}

func (c *statDirCache) store(dir string, entry *statDirEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.dirs[dir]; ok {
		c.paths -= len(old.paths())
	}
	if _, exists := c.dirs[dir]; !exists && len(c.dirs) >= statDirCacheMaxDirs {
		c.dirs = map[string]*statDirEntry{}
		c.paths = 0
	}
	if c.paths+len(entry.paths()) > statDirCacheMaxPaths {
		return
	}
	c.dirs[dir] = entry
	c.paths += len(entry.paths())
}

func (c *statDirCache) drop(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.dirs[dir]; ok {
		c.paths -= len(old.paths())
		delete(c.dirs, dir)
	}
}

// notePath accounts one lazily recorded verdict.
func (c *statDirCache) notePath(dir string, entry *statDirEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dirs[dir] != entry {
		return
	}
	if c.paths >= statDirCacheMaxPaths {
		return
	}
	c.paths++
}

// validate returns the snapshot to use for dir in this pass, refreshing it
// when the directory signature moved since the snapshot was taken.
//
// The signature is sampled before the per-path probes, so a stored snapshot is
// never newer than the verdicts it holds: any change inside the directory after
// that sample moves the directory signature and is detected by the next
// request. That is what keeps external deletions immediate without a TTL.
func (c *statDirCache) validate(revision, dir string, svc *LibraryService) *statDirEntry {
	if c == nil || c.disabled {
		return nil
	}
	prev := c.snapshot(revision, dir)
	sig, ok := svc.statDirSignature(dir)
	if !ok {
		// The directory vanished or cannot be stat'ed: cached verdicts must
		// not survive, and this pass answers through per-path stats (only
		// ENOENT counts as a deletion there).
		c.drop(dir)
		return nil
	}
	if prev != nil && prev.sig == sig {
		return prev
	}
	verdicts := map[string]bool{}
	if prev != nil {
		// The directory moved: re-probe every path we hold a verdict for so
		// the snapshot matches the new state (a vanished video drops its film
		// on this very request).
		for _, path := range prev.paths() {
			verdicts[path] = svc.statMissing(path)
		}
	}
	entry := &statDirEntry{sig: sig, verdicts: verdicts}
	c.store(dir, entry)
	c.refreshes.Add(1)
	return entry
}

// statPass answers the availability probes of one collection build or one
// availability pass. It memoises path verdicts and validates each directory
// once, so a directory holding N judged paths costs one stat per request
// instead of N.
type statPass struct {
	svc       *LibraryService
	cache     *statDirCache
	revision  string
	sharedDir map[string]bool

	mu    sync.Mutex
	paths map[string]bool
	dirs  map[string]*statDirWait
}

type statDirWait struct {
	done  chan struct{}
	entry *statDirEntry
}

// gone mirrors library._gone: true when stat reports ENOENT for path.
func (p *statPass) gone(path string) bool {
	p.mu.Lock()
	if verdict, ok := p.paths[path]; ok {
		p.mu.Unlock()
		return verdict
	}
	p.mu.Unlock()
	verdict := p.resolve(path)
	p.mu.Lock()
	p.paths[path] = verdict
	p.mu.Unlock()
	return verdict
}

func (p *statPass) resolve(path string) bool {
	svc := p.svc
	if svc == nil {
		return false
	}
	if p.cache == nil || p.cache.disabled {
		return svc.statMissing(path)
	}
	dir := dirOf(path)
	if !p.sharedDir[dir] {
		// One judged path in this directory: a snapshot would add a stat.
		return svc.statMissing(path)
	}
	entry := p.dirEntry(dir)
	if entry == nil {
		p.cache.fallbacks.Add(1)
		return svc.statMissing(path)
	}
	if verdict, ok := entry.lookup(path); ok {
		p.cache.reuses.Add(1)
		return verdict
	}
	verdict := svc.statMissing(path)
	// A path first seen under an unchanged directory signature: remember the
	// verdict so the next request answers without a stat.
	if entry.record(path, verdict) {
		p.cache.notePath(dir, entry)
	}
	return verdict
}

// dirEntry validates dir once per pass and shares the result between the
// sharded workers.
func (p *statPass) dirEntry(dir string) *statDirEntry {
	p.mu.Lock()
	if wait, ok := p.dirs[dir]; ok {
		p.mu.Unlock()
		<-wait.done
		return wait.entry
	}
	wait := &statDirWait{done: make(chan struct{})}
	p.dirs[dir] = wait
	p.mu.Unlock()
	wait.entry = p.cache.validate(p.revision, dir, p.svc)
	close(wait.done)
	return wait.entry
}

// newStatPass starts the availability memo for one pass. pathsByDir holds the
// judged path count per directory: only directories with two or more judged
// paths can save syscalls by caching.
func (l *LibraryService) newStatPass(revision string, pathsByDir map[string]int) *statPass {
	shared := make(map[string]bool, len(pathsByDir))
	for dir, count := range pathsByDir {
		if count > 1 {
			shared[dir] = true
		}
	}
	cache := l.stat
	if cache == nil {
		// Services built without newLibraryService keep the plain per-path probe.
		cache = &statDirCache{disabled: true, dirs: map[string]*statDirEntry{}}
	}
	return &statPass{
		svc:       l,
		cache:     cache,
		revision:  revision,
		sharedDir: shared,
		paths:     map[string]bool{},
		dirs:      map[string]*statDirWait{},
	}
}

// entryDirCounts counts how many judged paths each directory of a collection
// entry holds. Only directories with two or more judged paths share one stat
// per request; a directory holding a single path keeps the plain per-path
// probe (a snapshot would add a syscall there). A collection entry is
// immutable after its build, so the count is computed once per entry.
func (l *LibraryService) entryDirCounts(entry *collectionEntry) map[string]int {
	entry.lock.Lock()
	if entry.dirCounts != nil {
		counts := entry.dirCounts
		entry.lock.Unlock()
		return counts
	}
	entry.lock.Unlock()
	counts := make(map[string]int, len(entry.paths))
	for _, paths := range entry.paths {
		for _, p := range paths {
			counts[dirOf(p)]++
		}
	}
	entry.lock.Lock()
	if entry.dirCounts == nil {
		entry.dirCounts = counts
	}
	value := entry.dirCounts
	entry.lock.Unlock()
	return value
}

// statMissing mirrors library._gone: a stat error is only a deletion when it
// is ENOENT.
func (l *LibraryService) statMissing(path string) bool {
	if err := l.statProbe(path); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return false
}

// statProbe is the single per-path availability probe.
func (l *LibraryService) statProbe(path string) error {
	if l.stat != nil && l.stat.latency > 0 {
		time.Sleep(l.stat.latency)
	}
	if l.stat != nil {
		l.stat.pathProbes.Add(1)
	}
	if l.srv != nil && l.srv.Deps.Stat != nil {
		return l.srv.Deps.Stat(path)
	}
	_, err := os.Stat(path)
	return err
}

// statDirSignature probes the directory that holds the judged paths.
func (l *LibraryService) statDirSignature(dir string) (dirSignature, bool) {
	if l.stat != nil && l.stat.latency > 0 {
		time.Sleep(l.stat.latency)
	}
	if l.stat != nil {
		l.stat.dirProbes.Add(1)
	}
	var info os.FileInfo
	var err error
	if l.srv != nil && l.srv.Deps.StatInfo != nil {
		info, err = l.srv.Deps.StatInfo(dir)
	} else {
		info, err = os.Stat(dir)
	}
	if err != nil || !info.IsDir() {
		return dirSignature{}, false
	}
	return dirSignatureOf(info), true
}

// dirOf returns the directory holding an already normalised path without
// filepath.Dir's cleaning pass (it runs for every judged path).
func dirOf(p string) string {
	i := strings.LastIndexAny(p, `/\`)
	if i < 0 {
		return "."
	}
	if i == 0 {
		return p[:1]
	}
	if i == 2 && p[1] == ':' {
		return p[:3]
	}
	return p[:i]
}