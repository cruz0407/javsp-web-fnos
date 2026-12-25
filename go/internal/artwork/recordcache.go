package artwork

import (
	"container/list"
	"strings"
	"sync"
	"time"
)

// Short-TTL read-only memo for task/catalog records (259 M-3).
//
// Opening a film detail fans out into a burst of artwork requests (cover,
// backdrop, fanart/0..N, preview, preview/status, playback). Every one of
// those handlers used to call TaskRepository.Record/CatalogArtworkRecord/
// CatalogDetail again, paying a SQLite query + payload JSON parse (+ the
// task_logs join for the preview/playback paths) per request.
//
// The memo keys on (kind, id), stores a defensive copy, and is invalidated by:
//   - the TaskStore write revision (StoreRevision, bumped by every write path
//     that calls bumpGeneration) so task completion/update/edit/delete takes
//     effect immediately inside the process;
//   - explicit invalidation after artwork's direct-SQL catalog writes that do
//     not go through TaskStore; a cache generation rejects a stale load that
//     started before the invalidation from writing its old value back;
//   - a short TTL (5s) which bounds staleness for external writers (another
//     process or a test repository without a revision counter).
//
// The cache is capacity-bounded (128 records) and per Service instance.
// Callers receive deep copies so mutating a record (updateCatalogCopy,
// getTaskForAPI) cannot poison the memo.
const (
	recordMemoTTLDefault = 5 * time.Second
	recordMemoCapacity   = 128
)

type taskStoreRevisioner interface {
	StoreRevision() uint64
}

type taskStoreRevisionBumper interface {
	BumpStoreRevision()
}

type recordMemoEntry struct {
	value   map[string]any // canonical copy; nil encodes "not found"
	rev     uint64
	expires time.Time
}

type recordMemoItem struct {
	key   string
	entry recordMemoEntry
}

type recordMemoCache struct {
	mu         sync.Mutex
	capacity   int
	order      *list.List
	items      map[string]*list.Element
	generation uint64
}

func newRecordMemoCache(capacity int) *recordMemoCache {
	return &recordMemoCache{capacity: capacity, order: list.New(), items: map[string]*list.Element{}}
}

func (c *recordMemoCache) get(key string) (recordMemoEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*recordMemoItem).entry, true
	}
	return recordMemoEntry{}, false
}

func (c *recordMemoCache) generationValue() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// putIfGeneration stores entry only when no invalidation happened since the
// caller started its load. The check and the write share the cache lock with
// removeID, so an invalidate/put race can never resurrect a stale record.
func (c *recordMemoCache) putIfGeneration(key string, entry recordMemoEntry, generation uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return false
	}
	if element, ok := c.items[key]; ok {
		item := element.Value.(*recordMemoItem)
		item.entry = entry
		c.order.MoveToFront(element)
		return true
	}
	element := c.order.PushFront(&recordMemoItem{key: key, entry: entry})
	c.items[key] = element
	if c.order.Len() > c.capacity {
		if oldest := c.order.Back(); oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*recordMemoItem).key)
		}
	}
	return true
}

func (c *recordMemoCache) removeID(id string) {
	if id == "" {
		return
	}
	suffix := "\x00" + id
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	for key, element := range c.items {
		if strings.HasSuffix(key, suffix) {
			c.order.Remove(element)
			delete(c.items, key)
		}
	}
}

func (c *recordMemoCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.order.Init()
	c.items = map[string]*list.Element{}
}

// memoCache lazily builds the per-Service record memo so zero-value Services
// constructed by tests behave the same as New().
func (s *Service) memoCache() *recordMemoCache {
	s.memoMu.Lock()
	defer s.memoMu.Unlock()
	if s.recordMemo == nil {
		s.recordMemo = newRecordMemoCache(recordMemoCapacity)
	}
	return s.recordMemo
}

func (s *Service) cacheNow() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) memoTTL() time.Duration {
	if s != nil && s.recordMemoTTL > 0 {
		return s.recordMemoTTL
	}
	return recordMemoTTLDefault
}

func (s *Service) storeRevision() uint64 {
	if s == nil || s.deps.Tasks == nil {
		return 0
	}
	if revisioner, ok := s.deps.Tasks.(taskStoreRevisioner); ok {
		return revisioner.StoreRevision()
	}
	return 0
}

// bumpStoreRevision advances the TaskStore process-local write revision after a
// direct-SQL library_films write that bypassed TaskStore's write paths (261
// L-4), so cached memo entries carrying the previous revision are not reused.
func (s *Service) bumpStoreRevision() {
	if s == nil || s.deps.Tasks == nil {
		return
	}
	if bumper, ok := s.deps.Tasks.(taskStoreRevisionBumper); ok {
		bumper.BumpStoreRevision()
	}
}

// memoizeRecord answers one record lookup from the short-TTL memo, loading it
// through load() on a miss. Errors are never cached. The returned map is a
// copy the caller may mutate; the cached canonical value stays untouched.
func (s *Service) memoizeRecord(kind, id string, load func() (map[string]any, error)) (map[string]any, error) {
	if id == "" {
		return load()
	}
	key := kind + "\x00" + id
	rev := s.storeRevision()
	now := s.cacheNow()
	cache := s.memoCache()
	if cached, ok := cache.get(key); ok && cached.rev == rev && now.Before(cached.expires) {
		if cached.value == nil {
			return nil, nil
		}
		return deepCopyMap(cached.value), nil
	}
	// Capture the invalidation generation right before load: an invalidate
	// that completes after this point rejects the stale write-back below.
	generation := cache.generationValue()
	value, err := load()
	if err != nil {
		return nil, err
	}
	stored := recordMemoEntry{rev: rev, expires: now.Add(s.memoTTL())}
	if value != nil {
		stored.value = deepCopyMap(value)
	}
	cache.putIfGeneration(key, stored, generation)
	if value == nil {
		return nil, nil
	}
	return value, nil
}

// invalidateRecordMemo drops every cached record kind for one film id. Used
// after direct-SQL catalog writes that bypass TaskStore's revision bump.
func (s *Service) invalidateRecordMemo(id string) {
	if s == nil {
		return
	}
	s.memoCache().removeID(id)
}
