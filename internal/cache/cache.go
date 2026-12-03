// Package cache holds the content-addressed per-component availability
// cache. Keys incorporate a fingerprint of the component's catalog content
// (groups/options/active flags/compatibility tables) and the local selection
// signature, so a merchant change to one component only changes that
// component's keys; every other component keeps serving cached results.
package cache

import (
	"sync"

	"example.com/service-pilot/s10/internal/csp"
)

// Cache is a concurrency-safe map of immutable Availability results.
type Cache struct {
	mu      sync.Mutex
	entries map[string]*csp.Availability
	hits    int64
	misses  int64
}

// New creates an empty cache.
func New() *Cache {
	return &Cache{entries: make(map[string]*csp.Availability)}
}

// Get returns the cached result for key if present (hit=true); otherwise it
// runs compute (outside the lock so a slow solve never blocks unrelated
// lookups), stores the result and returns hit=false. The returned pointer is
// treated as immutable by callers.
func (c *Cache) Get(key string, compute func() *csp.Availability) (*csp.Availability, bool) {
	c.mu.Lock()
	if r, ok := c.entries[key]; ok {
		c.hits++
		c.mu.Unlock()
		return r, true
	}
	c.mu.Unlock()

	r := compute()

	c.mu.Lock()
	c.entries[key] = r
	c.misses++
	c.mu.Unlock()
	return r, false
}

// Counters returns lifetime hit/miss totals.
func (c *Cache) Counters() (hits, misses int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

// Len returns the number of cached entries.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Reset clears all entries and counters (used by tests that want a cold
// cache while keeping the same service).
func (c *Cache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*csp.Availability)
	c.hits = 0
	c.misses = 0
}
