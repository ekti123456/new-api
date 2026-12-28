package imagewire

import (
	"bytes"
	"container/list"
	"sync"
	"time"
)

type cacheKey struct {
	scope Scope
	ref   ref
}
type entry struct {
	key   cacheKey
	data  []byte
	until time.Time
}

// Cache stores only the individual quoted data URI, never a request buffer
// or an address from which to fetch an image. Expiry also runs when idle.
type Cache struct {
	mu          sync.Mutex
	entries     map[cacheKey]*entry
	fifo        list.List
	used, limit int64
	ttl         time.Duration
	timer       *time.Timer
}

func NewCache(limit int64, ttl time.Duration) *Cache {
	if limit <= 0 || ttl <= 0 {
		return nil
	}
	return &Cache{entries: make(map[cacheKey]*entry), limit: limit, ttl: ttl}
}

const overhead = 256

func (c *Cache) prune(now time.Time, reserve int64) {
	for c.fifo.Len() != 0 {
		front := c.fifo.Front()
		e := front.Value.(*entry)
		if e.until.After(now) && c.used+reserve <= c.limit {
			break
		}
		c.fifo.Remove(front)
		delete(c.entries, e.key)
		c.used -= int64(len(e.data)) + overhead
	}
}
func (c *Cache) schedule() {
	if c.timer == nil && c.fifo.Len() > 0 {
		c.timer = time.AfterFunc(time.Until(c.fifo.Front().Value.(*entry).until), func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.timer = nil
			c.prune(time.Now(), 0)
			c.schedule()
		})
	}
}
func (c *Cache) lookup(scope Scope, spans []span) ([][]byte, bool) {
	if c == nil || scope == (Scope{}) {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(time.Now(), 0)
	result := make([][]byte, len(spans))
	for i, sp := range spans {
		e := c.entries[cacheKey{scope, sp.link}]
		if e == nil {
			return nil, false
		}
		result[i] = e.data
	}
	return result, true
}

// Store acknowledges all new entries as one batch or none. Returning a
// random receipt prevents addressing another caller's blob by a known hash.
func (c *Cache) Store(scope Scope, offer string, body []byte, images Images) string {
	if c == nil || scope == (Scope{}) || !ValidOffer(offer) || len(images.spans) == images.Reused {
		return ""
	}
	var total int64
	for _, sp := range images.spans {
		if sp.link != (ref{}) {
			continue
		}
		if sp.start < 0 || sp.end > len(body) || sp.start >= sp.end {
			return ""
		}
		total += int64(sp.end-sp.start) + overhead
	}
	if total > c.limit {
		return ""
	}
	id := nonce()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.prune(now, total)
	for i, sp := range images.spans {
		if sp.link != (ref{}) {
			continue
		}
		e := &entry{key: cacheKey{scope, ref{id, uint16(i)}}, data: bytes.Clone(body[sp.start:sp.end]), until: now.Add(c.ttl)}
		c.entries[e.key] = e
		c.fifo.PushBack(e)
	}
	c.used += total
	c.schedule()
	return offer + "." + id.String()
}
