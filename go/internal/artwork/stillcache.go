package artwork

import (
	"bufio"
	"container/list"
	"context"
	"crypto/sha256"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"javsp-go/internal/imaging"
	"javsp-go/internal/readtrace"
)

// Stat-keyed artwork decision caches, porting the two functools.lru_cache
// layers Python keeps in vendor/JavSP/javsp/artwork_validation.py:
//
//   - _cached_placeholder(path, size, mtime_ns, ctime_ns)  maxsize=2048
//   - _still_signature(path, size, mtime_ns, ctime_ns)     maxsize=512
//
// Without them every detail request re-decoded and re-resized the whole still
// gallery (the 189·P12 NAS cold/hot 40x gap): Python answers repeats from the
// caches while Go repeated the full pure-Go decode + generic-kernel resize.
// The key carries the resolved path plus size/mtime/ctime so a replaced or
// edited file invalidates exactly like Python's key does.

// stillStatKey mirrors the lru_cache key tuple (resolved path, size,
// mtime_ns, ctime_ns).
type stillStatKey struct {
	path    string
	size    int64
	mtimeNs int64
	ctimeNs int64
}

// resolvedDirs memoizes directory symlink resolution (one EvalSymlinks per
// directory instead of one per file per call). Content freshness stays with
// the stat key: a replaced/edited file moves size/mtime/ctime and misses, and
// a retargeted directory link with byte-identical stat is the same inode
// content, so the cached decision remains valid.
var resolvedDirs sync.Map

// resolveDirCached memoizes directory symlink resolution (one EvalSymlinks per
// directory instead of one per file per call). Content freshness stays with
// the stat key: a replaced/edited file moves size/mtime/ctime and misses, and
// a retargeted directory link with byte-identical stat is the same inode
// content, so the cached decision remains valid.
func resolveDirCached(dir string) string {
	dirKey := filepath.Clean(dir)
	if cached, ok := resolvedDirs.Load(dirKey); ok {
		return cached.(string)
	}
	resolved := dirKey
	if real, symErr := filepath.EvalSymlinks(dirKey); symErr == nil {
		resolved = real
	}
	resolvedDirs.Store(dirKey, resolved)
	return resolved
}

// stillKey stats one path into its cache key. ok=false mirrors Python's
// OSError boundary (missing/unreadable file -> not a placeholder / skipped).
func stillKey(path string) (stillStatKey, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return stillStatKey{}, false
	}
	return statKeyOf(path, info)
}

// stillLRU is a mutex-guarded LRU with the lru_cache eviction semantics
// (hit moves to front, insert evicts the least recently used entry).
type stillLRU struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[stillStatKey]*list.Element
}

type stillLRUEntry struct {
	key   stillStatKey
	value any
}

func newStillLRU(capacity int) *stillLRU {
	return &stillLRU{
		capacity: capacity,
		order:    list.New(),
		items:    make(map[stillStatKey]*list.Element),
	}
}

func (c *stillLRU) get(key stillStatKey) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*stillLRUEntry).value, true
	}
	return nil, false
}

func (c *stillLRU) has(key stillStatKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.items[key]
	return ok
}

func (c *stillLRU) put(key stillStatKey, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		element.Value.(*stillLRUEntry).value = value
		c.order.MoveToFront(element)
		return
	}
	element := c.order.PushFront(&stillLRUEntry{key: key, value: value})
	c.items[key] = element
	if c.order.Len() > c.capacity {
		oldest := c.order.Back()
		if oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*stillLRUEntry).key)
		}
	}
}

var (
	placeholderCache = newStillLRU(2048)
	signatureCache   = newStillLRU(512)
)

// stillSignature mirrors _still_signature's (digest, aspect, thumbnail)
// tuple; hasThumb=false is the thumbnail=None branch (decode failure or
// >64MP) where dedup falls back to the digest alone.
type stillSignature struct {
	digest   [32]byte
	aspect   float64
	thumb    []uint8
	hasThumb bool
}

// placeholderFromImage is validate_image's decision on a decoded image:
// min_side=1, the 64MP ceiling, the 90/122 aspect gate and the 16x16 DMM
// luminance comparison. The 16x16 sample is Pillow's LANCZOS resample of
// convert('L') (189·P13); CatmullRom/fast-scale samples drift past the 2.5
// MAE gate on the real NOW PRINTING artwork and kept it as a still.
func placeholderFromImage(img image.Image) bool {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 || w*h > 64_000_000 {
		return false
	}
	if math.Abs(float64(w)/float64(h)-90.0/122.0) > 0.015 {
		return false
	}
	return grayMatchesDMM(imaging.PillowLanczosGray16(img))
}

// signatureFromImage is _still_signature's (digest, aspect, thumbnail) on a
// decoded image; the digest-only branch mirrors thumbnail=None.
func signatureFromImage(img image.Image, content []byte, digest [32]byte) stillSignature {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 || w*h > 64_000_000 {
		return stillSignature{digest: digest}
	}
	oriented := imaging.AutoOrient(img, content)
	ob := oriented.Bounds()
	outW, outH := ob.Dx(), ob.Dy()
	if outW <= 0 || outH <= 0 {
		return stillSignature{digest: digest}
	}
	sig := stillSignature{digest: digest, aspect: float64(outW) / float64(outH)}
	// 32x32 LANCZOS RGB thumbnail, Pillow's _still_signature kernel.
	sig.thumb = imaging.PillowLanczosRGB32(oriented)
	sig.hasThumb = true
	return sig
}

// computePlaceholder derives only the placeholder verdict (one read, one
// decode), matching _cached_placeholder's work profile.
func computePlaceholder(key stillStatKey) bool {
	content, err := readtrace.ReadFile(key.path)
	if err != nil {
		return false
	}
	// decode per computeStill without the 210 shared-decode retention table (byte-identical output)
	img, err := imaging.DecodeBytes(content)
	if err != nil {
		return false
	}
	return placeholderFromImage(img)
}

// placeholderFromContent is is_placeholder's verdict on already-read bytes:
// validate_image only reaches the 16x16 DMM luminance sample for images whose
// raw aspect is within 0.015 of 90/122, and every open/verify/load failure
// yields "not a placeholder" (the OSError/ValueError boundary caught by
// _cached_placeholder). Checking the header aspect before decoding skips the
// full decode + LANCZOS for ordinary 16:9/3:2 stills while keeping the exact
// result for every case (189·P15 cold-gallery fast path).
func placeholderFromContent(content []byte) bool {
	cfg, _, err := imaging.DecodeConfigBytes(content)
	if err != nil {
		return false
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 64_000_000 {
		return false
	}
	if math.Abs(float64(cfg.Width)/float64(cfg.Height)-90.0/122.0) > 0.015 {
		return false
	}
	img, err := imaging.DecodeBytes(content)
	if err != nil {
		return false
	}
	return placeholderFromImage(img)
}

// stillDecodeCount counts computeStill calls so tests (and the cold-first
// gate) can assert a gallery is decoded once per still instead of once per
// concurrent request.
var stillDecodeCount atomic.Int64

// computeStill derives BOTH cached decisions from one read and one decode
// for the parallel warm: the values are deterministic functions of the file
// bytes, so sharing the decode is a pure speedup over Python's two independent
// cache misses.
func computeStill(key stillStatKey) (bool, stillSignature, error) {
	stillDecodeCount.Add(1)
	content, err := readtrace.ReadFile(key.path)
	if err != nil {
		return false, stillSignature{}, err
	}
	digest := sha256.Sum256(content)
	// Share this decode with a concurrent fanart slice derivative for the same
	// still (210): the detail page's signature pass and its width=320 slice
	// requests both decode the file within milliseconds.
	img, err := imaging.DecodeBytes(content)
	if err != nil {
		return false, stillSignature{digest: digest}, nil
	}
	return placeholderFromImage(img), signatureFromImage(img, content, digest), nil
}

// stillFlight is one in-flight computeStill for a stat key.
type stillFlight struct {
	done        chan struct{}
	placeholder bool
	sig         stillSignature
	err         error
}

// stillFlights coalesces concurrent decodes of the same still. The cold NAS
// detail paint decodes the whole gallery on the detail request and again on
// each concurrent fanart/{index>0} request (six requests, 17 stills each = 102
// pure-Go decodes on the 189·193 cold first paint); one shared computation per
// stat key turns that into 17.
var stillFlights = struct {
	mu sync.Mutex
	m  map[stillStatKey]*stillFlight
}{m: map[stillStatKey]*stillFlight{}}

// computeStillShared returns the placeholder verdict and dedup signature for
// one stat key, running computeStill at most once across concurrent callers
// and caching both decisions. Memory of the result belongs to the caller: the
// LRUs carry the freshness key.
func computeStillShared(key stillStatKey) (bool, stillSignature, error) {
	return computeStillSharedContext(context.Background(), key)
}

// computeStillSharedContext is computeStillShared with a caller cancellation
// checkpoint. The check happens before this caller starts an expensive read/
// decode or joins a flight; a canceled waiter stops waiting (ctx.Err) without
// interrupting the flight another request may still need. Once a flight owns
// the decode it runs to completion and caches the complete deterministic
// decision: a canceled owner never publishes a partial result and never leaves
// waiters hanging.
func computeStillSharedContext(ctx context.Context, key stillStatKey) (bool, stillSignature, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, stillSignature{}, err
	}
	if placeholder, ok := placeholderCache.get(key); ok {
		if sig, okSig := signatureCache.get(key); okSig {
			return placeholder.(bool), sig.(stillSignature), nil
		}
	}
	// Persistent decision cache (phase 2): a cold process reuses decisions for
	// unchanged files (same stat vector) without reading the original still.
	if store := currentDecisionStore(); store != nil {
		if placeholder, sig, ok := store.lookup(key); ok {
			placeholderCache.put(key, placeholder)
			signatureCache.put(key, sig)
			return placeholder, sig, nil
		}
	}
	stillFlights.mu.Lock()
	if flight, ok := stillFlights.m[key]; ok {
		stillFlights.mu.Unlock()
		select {
		case <-flight.done:
			return flight.placeholder, flight.sig, flight.err
		case <-ctx.Done():
			return false, stillSignature{}, ctx.Err()
		}
	}
	// Re-check under the flight lock: a flight that just finished wrote both
	// caches before removing itself, so a caller that missed the caches above
	// while that flight was ending must not start a second decode.
	if cachedPlaceholder, ok := placeholderCache.get(key); ok {
		if cachedSig, okSig := signatureCache.get(key); okSig {
			stillFlights.mu.Unlock()
			return cachedPlaceholder.(bool), cachedSig.(stillSignature), nil
		}
	}
	if err := ctx.Err(); err != nil {
		stillFlights.mu.Unlock()
		return false, stillSignature{}, err
	}
	flight := &stillFlight{done: make(chan struct{})}
	stillFlights.m[key] = flight
	stillFlights.mu.Unlock()
	// From here the decode is owned: already-started work cannot be interrupted
	// safely, so finish and cache the complete decision for any shared waiter.
	flight.placeholder, flight.sig, flight.err = computeStill(key)
	if flight.err == nil {
		placeholderCache.put(key, flight.placeholder)
		signatureCache.put(key, flight.sig)
		if store := currentDecisionStore(); store != nil {
			store.store(key, flight.placeholder, flight.sig)
		}
	}
	stillFlights.mu.Lock()
	if stillFlights.m[key] == flight {
		delete(stillFlights.m, key)
	}
	stillFlights.mu.Unlock()
	close(flight.done)
	return flight.placeholder, flight.sig, flight.err
}

// headerPlaceholder answers is_placeholder from the image header alone. The
// DMM NOW PRINTING gate is an aspect test (90/122 +/- 0.015), so a still whose
// header aspect lies elsewhere cannot be a placeholder: Python's
// validate_image decodes fully but returns False for every non-DMM aspect, so
// the header verdict is the same answer without the pure-Go decode (the P15
// fanart/0 fast path, generalised to every gallery candidate). Only the rare
// DMM-shaped file is decoded.
func headerPlaceholder(key stillStatKey) bool {
	file, err := readtrace.Open(key.path)
	if err != nil {
		return false
	}
	cfg, _, err := imaging.DecodeConfigReader(bufio.NewReaderSize(file, 32*1024))
	_ = file.Close()
	if err != nil {
		return false
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 64_000_000 {
		return false
	}
	if math.Abs(float64(cfg.Width)/float64(cfg.Height)-90.0/122.0) > 0.015 {
		return false
	}
	content, err := readtrace.ReadFile(key.path)
	if err != nil {
		return false
	}
	return placeholderFromContent(content)
}

// candidatePlaceholder answers is_placeholder for a gallery candidate, header
// first and memoized in the stat-keyed 2048-entry LRU (same key as Python's
// lru_cache).
func candidatePlaceholder(key stillStatKey) bool {
	if value, ok := placeholderCache.get(key); ok {
		return value.(bool)
	}
	if store := currentDecisionStore(); store != nil {
		if placeholder, sig, ok := store.lookup(key); ok {
			placeholderCache.put(key, placeholder)
			signatureCache.put(key, sig)
			return placeholder
		}
	}
	placeholder := headerPlaceholder(key)
	placeholderCache.put(key, placeholder)
	return placeholder
}

// grayMatchesDMM is _known_placeholder's mean-absolute-error test against the
// 16x16 DMM NOW PRINTING luminance reference.
func grayMatchesDMM(gray []uint8) bool {
	if len(gray) != len(dmmReference) {
		return false
	}
	var total int
	for i := range gray {
		diff := int(gray[i]) - int(dmmReference[i])
		if diff < 0 {
			diff = -diff
		}
		total += diff
	}
	return float64(total)/float64(len(gray)) <= 2.5
}

// cachedPlaceholder answers is_placeholder through the 2048-entry LRU.
func cachedPlaceholder(key stillStatKey) bool {
	if value, ok := placeholderCache.get(key); ok {
		return value.(bool)
	}
	if store := currentDecisionStore(); store != nil {
		if placeholder, sig, ok := store.lookup(key); ok {
			placeholderCache.put(key, placeholder)
			signatureCache.put(key, sig)
			return placeholder
		}
	}
	placeholder := computePlaceholder(key)
	placeholderCache.put(key, placeholder)
	return placeholder
}

// cachedSignature answers _still_signature through the 512-entry LRU. A miss
// shares the gallery decode with a concurrent warm (computeStillShared) and
// also fills the placeholder verdict that computeStill derives from the same
// decoded frame.
func cachedSignature(key stillStatKey) (stillSignature, error) {
	return cachedSignatureContext(context.Background(), key)
}

func cachedSignatureContext(ctx context.Context, key stillStatKey) (stillSignature, error) {
	if value, ok := signatureCache.get(key); ok {
		return value.(stillSignature), nil
	}
	_, sig, err := computeStillSharedContext(ctx, key)
	if err != nil {
		return stillSignature{}, err
	}
	return sig, nil
}

// WarmStills precomputes the placeholder/signature caches for a gallery in
// parallel (decode is CPU-bound and per-file independent), so the sequential
// classification loop that follows hits warm caches. Dedup order is untouched:
// StillDuplicates.Add still consumes paths in gallery order, exactly like
// Python's serial loop. This is the Go concurrency answer to Pillow's C-speed
// decode on the cold detail path.
func WarmStills(paths []string) {
	keys := make([]stillStatKey, 0, len(paths))
	for _, path := range paths {
		if key, ok := stillKey(path); ok {
			keys = append(keys, key)
		}
	}
	WarmStillKeys(keys)
}

// WarmStillKeys is WarmStills for keys the caller already resolved (the
// gallery scan stats each file exactly once, so warming must not re-stat).
func WarmStillKeys(keys []stillStatKey) {
	WarmStillKeysContext(context.Background(), keys)
}

// WarmStillKeysContext is WarmStillKeys with cancellation checkpoints before
// each queued job starts. Jobs already running finish and cache their complete
// decision (a pure-Go decode cannot be interrupted and a shared flight may
// have another waiter); jobs not yet started are dropped when ctx is done, so
// a detail request abandoned by fast navigation stops reading the rest of the
// gallery.
func WarmStillKeysContext(ctx context.Context, keys []stillStatKey) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
	}
	jobs := make([]stillStatKey, 0, len(keys))
	seen := make(map[stillStatKey]bool, len(keys))
	for _, key := range keys {
		if key.path == "" || seen[key] {
			continue
		}
		seen[key] = true
		if placeholderCache.has(key) && signatureCache.has(key) {
			continue
		}
		jobs = append(jobs, key)
	}
	if len(jobs) == 0 {
		return
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > len(jobs) {
		workers = len(jobs)
	}
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	queue := make(chan stillStatKey)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case key, ok := <-queue:
					if !ok || ctx.Err() != nil {
						return
					}
					// computeStillSharedContext coalesces with a concurrent
					// request's warm of the same still (detail + fanart/1..N)
					// and stops this waiter early if the request was canceled.
					_, _, _ = computeStillSharedContext(ctx, key)
				}
			}
		}()
	}
feed:
	for _, key := range jobs {
		select {
		case queue <- key:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
}
