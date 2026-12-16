package httpsrv

import (
	"sync"
)

// MetricsCache reproduces task_store.catalog_metrics' 0.5s TTL coalescing.
// A2 wires Fetch to the task_store query and Key/Revision to the database path
// and process-local write generation; every caller receives a copy.
type MetricsCache struct {
	TTL      float64 // seconds, default 0.5
	Clock    func() float64
	Key      func() string
	Revision func() string
	Fetch    func() (*OrderedMap, error)

	mu          sync.Mutex
	has         bool
	cachedKey   string
	cachedRev   string
	cachedValue *OrderedMap
	expiry      float64
}

func (c *MetricsCache) now() float64 {
	if c.Clock != nil {
		return c.Clock()
	}
	return nowSeconds()
}

func (c *MetricsCache) ttl() float64 {
	if c.TTL > 0 {
		return c.TTL
	}
	return 0.5
}

// Get returns the cached metrics when the key/revision match and the TTL has
// not expired; otherwise it calls Fetch and caches the result for 0.5 seconds.
func (c *MetricsCache) Get() (*OrderedMap, error) {
	key := ""
	if c.Key != nil {
		key = c.Key()
	}
	rev := ""
	if c.Revision != nil {
		rev = c.Revision()
	}
	now := c.now()
	c.mu.Lock()
	if c.has && c.cachedKey == key && c.cachedRev == rev && c.expiry > now {
		value := c.cachedValue.Clone()
		c.mu.Unlock()
		return value, nil
	}
	c.mu.Unlock()
	value, err := c.Fetch()
	if err != nil {
		return nil, err
	}
	if value == nil {
		value = NewOrderedMap()
	}
	c.mu.Lock()
	c.has = true
	c.cachedKey = key
	c.cachedRev = rev
	c.cachedValue = value
	c.expiry = now + c.ttl()
	c.mu.Unlock()
	return value.Clone(), nil
}

// Invalidate drops the cached value immediately.
func (c *MetricsCache) Invalidate() {
	c.mu.Lock()
	c.has = false
	c.cachedValue = nil
	c.mu.Unlock()
}
