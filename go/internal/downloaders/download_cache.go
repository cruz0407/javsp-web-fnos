package downloaders

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// snapshotTTL mirrors download_cache's 5 second refresh window.
const snapshotTTL = 5 * time.Second

// Snapshot is the public view of one downloader's cached download list.
type Snapshot struct {
	ID         string
	Name       string
	Items      []TorrentItem
	Error      *string
	UpdatedAt  *string
	Refreshing bool
}

type snapshotEntry struct {
	items      []TorrentItem
	errText    *string
	updatedAt  *string
	checked    time.Time
	refreshing bool
}

// Cache mirrors javsp_web.download_cache: a single-flight snapshot cache keyed
// by the full downloader configuration (password included). Slow or offline
// downloaders never block a page request.
type Cache struct {
	mu      sync.Mutex
	entries map[string]*snapshotEntry

	refresh func(Settings) ([]TorrentItem, error)
	now     func() time.Time
	nowISO  func() string
}

// NewCache builds a cache using ListDownloads and the local clock.
func NewCache() *Cache {
	return newCache(ListDownloads, time.Now, httpsrv.NowISO)
}

func newCache(refresh func(Settings) ([]TorrentItem, error), now func() time.Time, nowISO func() string) *Cache {
	return &Cache{
		entries: map[string]*snapshotEntry{},
		refresh: refresh,
		now:     now,
		nowISO:  nowISO,
	}
}

// cacheKey mirrors download_cache._key: sha256 of the JSON settings with sorted
// keys. Go maps encode with sorted keys in pyjson.Dump.
func cacheKey(settings Settings) string {
	payload := map[string]any{
		"id":       settings.ID,
		"name":     settings.Name,
		"type":     settings.Type,
		"url":      settings.URL,
		"username": settings.Username,
		"password": settings.Password,
	}
	text := pyjson.DumpString(payload)
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Snapshots mirrors download_cache.snapshots: return one snapshot per
// configured downloader, pruning entries whose settings changed and starting a
// background refresh for entries that are stale or never checked.
func (c *Cache) Snapshots(list []Settings) []Snapshot {
	type launch struct {
		key      string
		settings Settings
	}
	c.mu.Lock()
	now := c.now()
	keyed := make([]struct {
		settings Settings
		key      string
	}, 0, len(list))
	keys := map[string]bool{}
	for _, settings := range list {
		key := cacheKey(settings)
		keys[key] = true
		keyed = append(keyed, struct {
			settings Settings
			key      string
		}{settings, key})
	}
	for key := range c.entries {
		if !keys[key] {
			delete(c.entries, key)
		}
	}
	started := make([]launch, 0)
	result := make([]Snapshot, 0, len(keyed))
	for _, entry := range keyed {
		current, ok := c.entries[entry.key]
		if !ok {
			current = &snapshotEntry{}
			c.entries[entry.key] = current
		}
		if !current.refreshing && (current.checked.IsZero() || now.Sub(current.checked) >= snapshotTTL) {
			current.refreshing = true
			started = append(started, launch{entry.key, entry.settings})
		}
		snapshot := Snapshot{
			ID:         entry.settings.ID,
			Name:       entry.settings.Name,
			Items:      cloneItems(current.items),
			Error:      cloneString(current.errText),
			UpdatedAt:  cloneString(current.updatedAt),
			Refreshing: current.refreshing,
		}
		result = append(result, snapshot)
	}
	c.mu.Unlock()
	for _, task := range started {
		key, settings := task.key, task.settings
		go c.refreshEntry(key, settings)
	}
	return result
}

func (c *Cache) refreshEntry(key string, settings Settings) {
	var result struct {
		items     []TorrentItem
		errText   *string
		updatedAt *string
	}
	items, err := c.refresh(settings)
	if err != nil {
		message := err.Error()
		result.items = []TorrentItem{}
		result.errText = &message
		result.updatedAt = nil
	} else {
		result.items = items
		if result.items == nil {
			result.items = []TorrentItem{}
		}
		result.errText = nil
		stamp := c.nowISO()
		result.updatedAt = &stamp
	}
	c.mu.Lock()
	if current, ok := c.entries[key]; ok {
		current.items = result.items
		current.errText = result.errText
		current.updatedAt = result.updatedAt
		current.refreshing = false
		current.checked = c.now()
	}
	c.mu.Unlock()
}

// Invalidate drops one cached entry (tests and configuration changes).
func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.entries = map[string]*snapshotEntry{}
	c.mu.Unlock()
}

func cloneItems(items []TorrentItem) []TorrentItem {
	out := make([]TorrentItem, len(items))
	copy(out, items)
	return out
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	text := *value
	return &text
}
