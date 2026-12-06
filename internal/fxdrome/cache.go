package fxdrome

import (
	"sync"
	"time"
)

// ttlCache is a small thread-safe map whose entries expire after ttl (0 = never).
// When it holds more than max entries, the oldest one is dropped.
type ttlCache[V any] struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	items map[string]cacheEntry[V]
}

type cacheEntry[V any] struct {
	value V
	at    time.Time
}

func newTTLCache[V any](max int, ttl time.Duration) *ttlCache[V] {
	return &ttlCache[V]{max: max, ttl: ttl, items: map[string]cacheEntry[V]{}}
}

func (c *ttlCache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok || (c.ttl > 0 && time.Since(e.at) > c.ttl) {
		var zero V
		return zero, false
	}
	return e.value, true
}

func (c *ttlCache[V]) set(key string, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items[key] = cacheEntry[V]{value, time.Now()}
	if len(c.items) <= c.max {
		return
	}
	oldest := key
	for k, e := range c.items {
		if e.at.Before(c.items[oldest].at) {
			oldest = k
		}
	}
	delete(c.items, oldest)
}
