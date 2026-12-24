package artwork

import (
	"container/list"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"javsp-go/internal/tasks"
)

// Stat-keyed fanart gallery directory-scan cache (259 M-3).
//
// Opening one film detail fires N concurrent fanart/{i} requests (plus the
// detail's own still classification). Each one called fanartGalleryCandidates
// and re-enumerated the same extrafanart directory: os.ReadDir/WalkDir plus
// one entry.Info per file. The candidate list is a pure function of the
// scanned directory tree, so it is memoized under (mode, root) and validated
// on every lookup by:
//
//   - directory signatures sampled before the scan (mtime/ctime/size); adding,
//     removing, renaming or replacing an entry moves the directory signature
//     and invalidates immediately (no TTL wait);
//   - a short TTL (default 5s) which bounds staleness for in-place file content
//     edits (which do not move the parent directory signature) and for a
//     directory whose readdir failed transiently;
//
// The cache is capacity-bounded (256 directories) and keyed by absolute root,
// so it cannot serve one film's gallery to another. Concurrent cold requests
// are coalesced by a single-flight per key: N fanart requests on a cold
// detail cause exactly one directory enumeration.
const (
	fanartScanTTLDefault = 5 * time.Second
	fanartScanCacheSize  = 256
)

type dirScanSignature struct {
	exists  bool
	mtimeNs int64
	ctimeNs int64
	size    int64
}

func dirScanSignatureOf(path string) dirScanSignature {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return dirScanSignature{}
	}
	return dirScanSignature{
		exists:  true,
		mtimeNs: info.ModTime().UnixNano(),
		ctimeNs: tasks.FileCtimeNs(info),
		size:    info.Size(),
	}
}

type fanartScannedDir struct {
	path string
	sig  dirScanSignature
}

type fanartScanEntry struct {
	key        string
	dirs       []fanartScannedDir
	candidates []galleryCandidate
	expires    time.Time
}

type fanartScanItem struct {
	key   string
	entry *fanartScanEntry
}

type fanartScanLRU struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[string]*list.Element
}

func newFanartScanLRU(capacity int) *fanartScanLRU {
	return &fanartScanLRU{capacity: capacity, order: list.New(), items: map[string]*list.Element{}}
}

func (c *fanartScanLRU) get(key string) *fanartScanEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*fanartScanItem).entry
	}
	return nil
}

func (c *fanartScanLRU) put(key string, entry *fanartScanEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		element.Value.(*fanartScanItem).entry = entry
		c.order.MoveToFront(element)
		return
	}
	element := c.order.PushFront(&fanartScanItem{key: key, entry: entry})
	c.items[key] = element
	if c.order.Len() > c.capacity {
		if oldest := c.order.Back(); oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*fanartScanItem).key)
		}
	}
}

func (c *fanartScanLRU) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	c.items = map[string]*list.Element{}
}

var fanartScans = newFanartScanLRU(fanartScanCacheSize)

var fanartScanCounters struct {
	scans     atomic.Int64
	hits      atomic.Int64
	misses    atomic.Int64
	dirChecks atomic.Int64
}

// backdropDirReads counts the directory reads in getBackdropPath: one per
// request (259 M-3), down from two.
var backdropDirReads atomic.Int64

type fanartScanFlight struct {
	done       chan struct{}
	candidates []galleryCandidate
}

var fanartScanFlights = struct {
	mu sync.Mutex
	m  map[string]*fanartScanFlight
}{m: map[string]*fanartScanFlight{}}

// clearFanartScanCache drops every cached directory scan. Tests use it after
// in-place file edits to model TTL expiry; production invalidates through the
// directory signature or the TTL.
func clearFanartScanCache() {
	fanartScans.clear()
}

func resetFanartScanCounters() {
	fanartScanCounters.scans.Store(0)
	fanartScanCounters.hits.Store(0)
	fanartScanCounters.misses.Store(0)
	fanartScanCounters.dirChecks.Store(0)
}

func fanartScanStats() (scans, hits, misses, dirChecks int64) {
	return fanartScanCounters.scans.Load(),
		fanartScanCounters.hits.Load(),
		fanartScanCounters.misses.Load(),
		fanartScanCounters.dirChecks.Load()
}

// fanartScanTTL returns the cache TTL for a service. A zero-value Service (used
// by package-level detail helpers) gets the production default.
func (s *Service) fanartScanTTL() time.Duration {
	if s != nil && s.scanTTL > 0 {
		return s.scanTTL
	}
	return fanartScanTTLDefault
}

// fanartRootFor resolves the gallery root exactly like the Python
// _fanart_paths branch: configured save_dir (non-recursive) wins over a
// directory input (recursive) over the input's parent (non-recursive). ok is
// false when the resulting root is not a directory, in which case the caller
// returns no candidates.
func fanartRootFor(inputPath string, output map[string]any) (root string, recursive bool, ok bool) {
	target := inputPath
	rootValue := trimmed(output["save_dir"])
	if rootValue != "" && isDir(rootValue) {
		return rootValue, false, true
	}
	if isDir(target) {
		return target, true, true
	}
	root = filepath.Dir(target)
	if root == "" || !isDir(root) {
		return root, false, false
	}
	return root, false, true
}

func fanartScanKey(root string, recursive bool) string {
	if recursive {
		return "r\x00" + root
	}
	return "n\x00" + root
}

// fanartScanLookup validates a cached directory scan against the current
// directory signatures and TTL. It returns a copy-safe entry (immutable).
func (s *Service) fanartScanLookup(key string, now time.Time) *fanartScanEntry {
	entry := fanartScans.get(key)
	if entry == nil {
		fanartScanCounters.misses.Add(1)
		return nil
	}
	if !now.Before(entry.expires) {
		fanartScanCounters.misses.Add(1)
		return nil
	}
	for _, dir := range entry.dirs {
		fanartScanCounters.dirChecks.Add(1)
		if dirScanSignatureOf(dir.path) != dir.sig {
			fanartScanCounters.misses.Add(1)
			return nil
		}
	}
	fanartScanCounters.hits.Add(1)
	return entry
}

// fanartCandidatesForRoot answers the candidate list for one gallery root,
// coalescing concurrent cold requests and reusing the directory scan across
// the detail's fanart burst.
func (s *Service) fanartCandidatesForRoot(root string, recursive bool) []galleryCandidate {
	key := fanartScanKey(root, recursive)
	now := s.cacheNow()
	if entry := s.fanartScanLookup(key, now); entry != nil {
		return append([]galleryCandidate(nil), entry.candidates...)
	}
	fanartScanFlights.mu.Lock()
	if flight, ok := fanartScanFlights.m[key]; ok {
		fanartScanFlights.mu.Unlock()
		<-flight.done
		return append([]galleryCandidate(nil), flight.candidates...)
	}
	flight := &fanartScanFlight{done: make(chan struct{})}
	fanartScanFlights.m[key] = flight
	fanartScanFlights.mu.Unlock()
	// Another request may have populated the cache between our lookup and the
	// flight lock; reuse it instead of scanning twice.
	now = s.cacheNow()
	if entry := s.fanartScanLookup(key, now); entry != nil {
		flight.candidates = append([]galleryCandidate(nil), entry.candidates...)
		s.finishFanartScanFlight(key, flight)
		return flight.candidates
	}
	fanartScanCounters.scans.Add(1)
	candidates, dirs, cacheable := scanFanartGallery(root, recursive)
	if cacheable {
		fanartScans.put(key, &fanartScanEntry{
			key:        key,
			dirs:       dirs,
			candidates: append([]galleryCandidate(nil), candidates...),
			expires:    now.Add(s.fanartScanTTL()),
		})
	}
	flight.candidates = candidates
	s.finishFanartScanFlight(key, flight)
	return candidates
}

func (s *Service) finishFanartScanFlight(key string, flight *fanartScanFlight) {
	fanartScanFlights.mu.Lock()
	if fanartScanFlights.m[key] == flight {
		delete(fanartScanFlights.m, key)
	}
	fanartScanFlights.mu.Unlock()
	close(flight.done)
}

// scanFanartGallery enumerates one gallery tree, capturing each visited
// directory's signature BEFORE reading its entries (a change after the sample
// moves the signature and invalidates the entry on the next lookup).
func scanFanartGallery(root string, recursive bool) ([]galleryCandidate, []fanartScannedDir, bool) {
	var candidates []galleryCandidate
	collect := func(path string, info os.FileInfo) {
		if info.IsDir() || !imageExtensions[suffixOf(path)] {
			return
		}
		if strings.ToLower(filepath.Base(filepath.Dir(path))) != "extrafanart" {
			return
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return
		}
		if len(splitPathParts(rel)) > 6 {
			return
		}
		// One stat per gallery file: the key feeds the placeholder and dedup
		// lookups below (189·P12 warm revalidation cache).
		key, ok := statKeyOf(path, info)
		candidates = append(candidates, galleryCandidate{path: path, key: key, ok: ok})
	}
	if !recursive {
		gallery := filepath.Join(root, "extrafanart")
		sig := dirScanSignatureOf(gallery)
		dirs := []fanartScannedDir{{path: gallery, sig: sig}}
		if !sig.exists {
			sortFanartCandidates(candidates)
			return candidates, dirs, true
		}
		entries, err := os.ReadDir(gallery)
		if err != nil {
			// Transient permission/IO failure: do not cache an empty answer.
			sortFanartCandidates(candidates)
			return candidates, dirs, false
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if info, err := entry.Info(); err == nil {
				collect(filepath.Join(gallery, entry.Name()), info)
			}
		}
		sortFanartCandidates(candidates)
		return candidates, dirs, true
	}
	var dirs []fanartScannedDir
	var walk func(dir string)
	walk = func(dir string) {
		sig := dirScanSignatureOf(dir)
		dirs = append(dirs, fanartScannedDir{path: dir, sig: sig})
		if !sig.exists {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(path)
				continue
			}
			if info, err := entry.Info(); err == nil {
				collect(path, info)
			}
		}
	}
	walk(root)
	sortFanartCandidates(candidates)
	return candidates, dirs, true
}

func sortFanartCandidates(candidates []galleryCandidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		ni := strings.ToLower(filepath.Base(candidates[i].path))
		nj := strings.ToLower(filepath.Base(candidates[j].path))
		if ni != nj {
			return ni < nj
		}
		return candidates[i].path < candidates[j].path
	})
}
