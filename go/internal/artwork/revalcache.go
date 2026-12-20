package artwork

import (
	"context"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"

	"javsp-go/internal/tasks"
)

// 189·P12 follow-up — warm cache for fanart/cover conditional revalidation.
//
// The NAS HAR showed the browser revalidating six fanart URLs with
// If-None-Match on every detail paint, and six concurrent 304s queued the
// preview request behind them (~1s UI stall). A 304 still has to prove the
// content is unchanged, which on the Python side is "stat + lru_cache lookup";
// the Go port paid 3-4 stats per gallery file (scan, placeholder check, dedup
// signature) plus whatever the gallery scan cost, every single request.
//
// This file answers the *list* question the still cache does not:
//
//  1. one directory read (os.ReadDir + DirEntry.Info, or WalkDir + Info)
//     supplies both the candidate names and their stat keys, so the
//     placeholder/dedup decisions reuse keys that were already stat'ed
//     instead of stat'ing every still three more times;
//  2. the decided gallery order (placeholder-filtered + deduped for fanart,
//     rank-ordered for cover) is memoized under the ordered stat vector of
//     the candidates, so a warm 304 also skips the O(n²) 32x32 thumbnail
//     comparison that StillDuplicates performs;
//  3. freshness is the stillcache stat key (resolved path, size, mtime_ns,
//     ctime_ns) — the exact model Python's lru_cache keys use — so a
//     replaced, edited, added or removed file changes the vector and misses.

// galleryCandidate is one directory entry together with the stat key its
// freshness is decided on. ok=false means the entry could not be stat'ed
// (race with a delete), which mirrors Python's OSError boundary: it is not a
// placeholder and dedup skips it.
type galleryCandidate struct {
	path string
	key  stillStatKey
	ok   bool
}

// resolveDir memoizes directory symlink resolution (one EvalSymlinks per
// directory). It shares resolvedDirs with stillKey so a path stat'ed through
// the gallery scan and through stillKey produces the identical cache key.
func resolveDir(dir string) string {
	return resolveDirCached(dir)
}

// statKeyOf builds the stillcache key for a path whose FileInfo is already in
// hand, so the gallery scan pays exactly one stat per file.
func statKeyOf(path string, info os.FileInfo) (stillStatKey, bool) {
	if info == nil {
		return stillStatKey{}, false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	abs = filepath.Clean(abs)
	dir, base := filepath.Split(abs)
	return stillStatKey{
		path:    filepath.Join(resolveDir(dir), base),
		size:    info.Size(),
		mtimeNs: info.ModTime().UnixNano(),
		ctimeNs: tasks.FileCtimeNs(info),
	}, true
}

// galleryDigest hashes the ordered candidate stat vector: the cache key of a
// decided gallery. Path order is part of the vector, so a rename that keeps
// every other attribute also misses (Python re-sorts by name).
func galleryDigest(kind string, candidates []galleryCandidate) [32]byte {
	hasher := sha256.New()
	hasher.Write([]byte(kind))
	var buf [8]byte
	writeUint := func(value uint64) {
		binary.LittleEndian.PutUint64(buf[:], value)
		hasher.Write(buf[:])
	}
	for _, candidate := range candidates {
		writeUint(uint64(len(candidate.path)))
		hasher.Write([]byte(candidate.path))
		if !candidate.ok {
			writeUint(1)
			continue
		}
		writeUint(0)
		// stillStatKey carries the resolved path; hash it too so a retargeted
		// symlinked gallery cannot reuse the old decision.
		writeUint(uint64(len(candidate.key.path)))
		hasher.Write([]byte(candidate.key.path))
		writeUint(uint64(candidate.key.size))
		writeUint(uint64(candidate.key.mtimeNs))
		writeUint(uint64(candidate.key.ctimeNs))
	}
	var out [32]byte
	copy(out[:], hasher.Sum(nil))
	return out
}

// digestLRU is the stat-vector-keyed memo of decided gallery orders
// (256 galleries: a detail view touches a handful, a library scan a few
// hundred).
type digestLRU struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[[32]byte]*list.Element
}

type digestLRUEntry struct {
	key   [32]byte
	value []string
}

func newDigestLRU(capacity int) *digestLRU {
	return &digestLRU{capacity: capacity, order: list.New(), items: make(map[[32]byte]*list.Element)}
}

func (c *digestLRU) get(key [32]byte) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*digestLRUEntry).value, true
	}
	return nil, false
}

func (c *digestLRU) put(key [32]byte, value []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		element.Value.(*digestLRUEntry).value = value
		c.order.MoveToFront(element)
		return
	}
	element := c.order.PushFront(&digestLRUEntry{key: key, value: value})
	c.items[key] = element
	if c.order.Len() > c.capacity {
		if oldest := c.order.Back(); oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*digestLRUEntry).key)
		}
	}
}

var galleryOrders = newDigestLRU(256)

// galleryCacheStats counts hits/misses so tests (and the gate) can assert the
// warm path, not just its wall time.
var galleryCacheStats struct {
	mu     sync.Mutex
	hits   int64
	misses int64
}

func noteGalleryHit(hit bool) {
	galleryCacheStats.mu.Lock()
	defer galleryCacheStats.mu.Unlock()
	if hit {
		galleryCacheStats.hits++
		return
	}
	galleryCacheStats.misses++
}

// galleryStats returns (hits, misses).
func galleryStats() (int64, int64) {
	galleryCacheStats.mu.Lock()
	defer galleryCacheStats.mu.Unlock()
	return galleryCacheStats.hits, galleryCacheStats.misses
}

// decideGallery resolves the ordered, placeholder-filtered and deduped gallery
// for a fanart candidate list, memoized by the candidate stat vector.
func decideGallery(kind string, candidates []galleryCandidate) []string {
	digest := galleryDigest(kind, candidates)
	if cached, ok := galleryOrders.get(digest); ok {
		noteGalleryHit(true)
		return append([]string(nil), cached...)
	}
	noteGalleryHit(false)
	keys := make([]stillStatKey, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.ok {
			keys = append(keys, candidate.key)
		}
	}
	// Parallel decode warm on the misses only; the warm caches turn the
	// sequential classification below into pure map lookups.
	WarmStillKeys(keys)
	filtered := make([]string, 0, len(candidates))
	duplicates := newStillDuplicates()
	for _, candidate := range candidates {
		if placeholderForKey(candidate.key, candidate.ok) {
			continue
		}
		distinct, err := duplicates.addKey(candidate.key, candidate.ok)
		if err != nil || !distinct {
			continue
		}
		filtered = append(filtered, candidate.path)
	}
	galleryOrders.put(digest, append([]string(nil), filtered...))
	return filtered
}

// orderedGalleryPaths memoizes an already-decided cover/fanart order (the
// cover rank sort, the include-placeholder listing) under the same stat
// vector, so a conditional revalidation does not redo the scan's ranking.
func orderedGalleryPaths(kind string, candidates []galleryCandidate, decide func() []string) []string {
	digest := galleryDigest(kind, candidates)
	if cached, ok := galleryOrders.get(digest); ok {
		noteGalleryHit(true)
		return append([]string(nil), cached...)
	}
	noteGalleryHit(false)
	decided := decide()
	galleryOrders.put(digest, append([]string(nil), decided...))
	return decided
}

// statImageFile stats a resolved artwork path (not a directory). Handlers that
// already resolved the path share this stat with imageResponseInfo so a
// conditional revalidation pays one stat for the source file, not two.
func statImageFile(path string) (os.FileInfo, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, os.ErrNotExist
	}
	return info, nil
}

// scanGallery reads one directory and returns its non-directory entries with
// their stat keys (one ReadDir + one Info per entry, no extra stat).
func scanGallery(dir string, accept func(name string) bool) []galleryCandidate {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]galleryCandidate, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if accept != nil && !accept(name) {
			continue
		}
		path := filepath.Join(dir, name)
		info, infoErr := entry.Info()
		if infoErr != nil {
			out = append(out, galleryCandidate{path: path})
			continue
		}
		key, ok := statKeyOf(path, info)
		out = append(out, galleryCandidate{path: path, key: key, ok: ok})
	}
	return out
}

// candidatesFromPaths stats each path once into a gallery candidate, so a
// caller that already holds a path list (the detail fanart counter) does not
// pay a separate stat for the placeholder check and the dedup signature.
func candidatesFromPaths(paths []string) []galleryCandidate {
	out := make([]galleryCandidate, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			out = append(out, galleryCandidate{path: path})
			continue
		}
		key, ok := statKeyOf(path, info)
		out = append(out, galleryCandidate{path: path, key: key, ok: ok})
	}
	return out
}

// ClassifyStills mirrors the detail endpoint's fanart classification
// (tasks._decorate_task): the placeholder split plus len(_unique_stills(good)).
// It resolves each path's stat key once and warms the decode caches in
// parallel, so a warm detail request is pure cache lookups.
func ClassifyStills(paths []string) (bad []string, good []string, distinct int) {
	bad, good, distinct, _ = classifyCandidatesContext(context.Background(), candidatesFromPaths(paths))
	return
}

// ClassifyStillsContext is ClassifyStills with cancellation checkpoints before
// expensive decodes. A canceled request gets ctx.Err and the partial count is
// discarded by the caller (never persisted).
func ClassifyStillsContext(ctx context.Context, paths []string) (bad []string, good []string, distinct int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	return classifyCandidatesContext(ctx, candidatesFromPaths(paths))
}

// ClassifyGalleryStills is ClassifyStills for a still gallery the caller has
// not read yet: one os.ReadDir plus one stat per file serves both the
// placeholder verdict and the dedup signature, instead of the detail's
// separate FanartPaths(includePlaceholders=true) scan followed by one stat per
// path inside ClassifyStills (210: the detail request paid three stat passes
// and two directory reads over the same gallery).
func ClassifyGalleryStills(inputPath string, output map[string]any) (bad []string, good []string, distinct int) {
	bad, good, distinct, _ = classifyCandidatesContext(context.Background(), (&Service{}).fanartGalleryCandidates(inputPath, output))
	return
}

// ClassifyGalleryStillsContext is ClassifyGalleryStills with cancellation
// checkpoints around the gallery scan/warm/classification. The detail handler
// returns early on ctx.Err instead of writing a partial fanart_count.
func ClassifyGalleryStillsContext(ctx context.Context, inputPath string, output map[string]any) (bad []string, good []string, distinct int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	candidates := (&Service{}).fanartGalleryCandidates(inputPath, output)
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	return classifyCandidatesContext(ctx, candidates)
}

// classifyCandidates is the shared placeholder-split + dedup count: every
// candidate's stat key was resolved by the scan (or candidatesFromPaths), so
// the decode caches are warmed in parallel and the ordered classification that
// follows is pure cache lookups.
func classifyCandidates(candidates []galleryCandidate) (bad []string, good []string, distinct int) {
	bad, good, distinct, _ = classifyCandidatesContext(context.Background(), candidates)
	return
}

func classifyCandidatesContext(ctx context.Context, candidates []galleryCandidate) (bad []string, good []string, distinct int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	keys := make([]stillStatKey, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.ok {
			keys = append(keys, candidate.key)
		}
	}
	WarmStillKeysContext(ctx, keys)
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	bad = make([]string, 0)
	good = make([]string, 0)
	duplicates := newStillDuplicates()
	for _, candidate := range candidates {
		if err = ctx.Err(); err != nil {
			return nil, nil, 0, err
		}
		if placeholderForKey(candidate.key, candidate.ok) {
			bad = append(bad, candidate.path)
			continue
		}
		good = append(good, candidate.path)
		if unique, addErr := duplicates.addKeyContext(ctx, candidate.key, candidate.ok); addErr == nil && unique {
			distinct++
		}
	}
	return bad, good, distinct, nil
}
