package requestplugin

import (
	"container/list"
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Only the bound, built-in image compressor uses this cache. Its effects
// completely specify the conversion. The original encoded string is hashed,
// never retained. Image index, JSON pointer and filename are request-local.
type imageCacheKey struct {
	scope, digest    [32]byte
	version, format  string
	quality, maxSide int
}

type imageFlight struct {
	key     imageCacheKey
	done    chan struct{}
	image   *encodedImage
	expires time.Time
}

// Entries are ordered by completion, with a fixed lifetime even on a hit.
// In-flight entries contain no payload and are independently bounded.
type imageResultCache struct {
	mu           sync.Mutex
	entries      map[imageCacheKey]*imageFlight
	ready        list.List
	bytes, limit int64
	ttl          time.Duration
	timer        *time.Timer
	history      imageHistory
}

func newImageResultCache(limit int64, ttl time.Duration) *imageResultCache {
	if limit <= 0 || ttl <= 0 {
		return nil
	}
	return &imageResultCache{entries: make(map[imageCacheKey]*imageFlight), limit: limit, ttl: ttl}
}

func (c *imageResultCache) removeOldest() {
	node := c.ready.Front()
	e := c.ready.Remove(node).(*imageFlight)
	delete(c.entries, e.key)
	c.bytes -= int64(len(e.image.data))
}

func (c *imageResultCache) prune(now time.Time) {
	for c.ready.Len() > 0 {
		oldest := c.ready.Front().Value.(*imageFlight)
		if oldest.expires.After(now) {
			break
		}
		c.removeOldest()
	}
}

// Expire images even when the server receives no more requests.
func (c *imageResultCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(time.Now())
	c.timer = nil
	if oldest := c.ready.Front(); oldest != nil {
		c.timer = time.AfterFunc(time.Until(oldest.Value.(*imageFlight).expires), c.expire)
	}
}

// claim returns a hit, an existing flight to wait on, or a new flight owned
// by the caller. Bypass reuse when the in-flight limit is reached.
func (c *imageResultCache) claim(k imageCacheKey) (hit *encodedImage, flight *imageFlight, owner bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(time.Now())
	if e := c.entries[k]; e != nil {
		if e.image != nil {
			return e.image, nil, false
		}
		return nil, e, false
	}
	if len(c.entries)-c.ready.Len() >= 1024 {
		return nil, nil, true
	}
	e := &imageFlight{key: k, done: make(chan struct{})}
	c.entries[k] = e
	return nil, e, true
}

// A failed job wakes waiters without sharing the originating request's
// failure (or its JSON paths). A waiter may still encode on its own context.
func (c *imageResultCache) publish(e *imageFlight, image *encodedImage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.image = image
	close(e.done)
	if image == nil || int64(len(image.data)) > c.limit {
		delete(c.entries, e.key)
		return
	}
	e.expires = time.Now().Add(c.ttl)
	c.ready.PushBack(e)
	c.bytes += int64(len(image.data))
	for c.ready.Len() > 1024 || c.bytes > c.limit {
		c.removeOldest()
	}
	if c.timer == nil {
		c.timer = time.AfterFunc(c.ttl, c.expire)
	}
}

// Hash in bounded chunks. A request which checked the history policy
// already has this digest. It never becomes part of an audit record.
func (m *inlineMedia) digest() [32]byte {
	if m.sha == [32]byte{} {
		var chunk [32 << 10]byte
		h := sha256.New()
		for s := m.data; len(s) > 0; {
			n := copy(chunk[:], s)
			h.Write(chunk[:n])
			s = s[n:]
		}
		h.Sum(m.sha[:0])
	}
	return m.sha
}

// compress coalesces a batch before the process semaphore. Every batch
// publishes its own jobs before waiting for any other batch, so overlapping
// requests in opposite image order cannot deadlock or consume extra slots.
func (p *imageReencodePool) compress(ctx context.Context, media []inlineMedia, effects []requestpatch.Effect, scope [32]byte, version string, stats *relaycommon.ImageCompressionStats) []mediaReencodeResult {
	shared := p.cache != nil && scope != [32]byte{}
	if stats == nil || (!shared && len(effects) < 2) {
		return p.reencode(ctx, media, effects, nil)
	}
	results := make([]mediaReencodeResult, len(effects))
	seen := make(map[imageCacheKey]int, len(effects))
	type job struct {
		index  int
		flight *imageFlight
	}
	var owners, waiting []job
	var work []requestpatch.Effect
	var duplicates [][2]int

	for i, effect := range effects {
		if err := ctx.Err(); err != nil {
			results[i].err = err
			break
		}
		item := media[effect.Media]
		if item.size() > maxReencodeBytes {
			continue
		}
		key := imageCacheKey{scope: scope, version: version, format: effect.Format, quality: effect.Quality, maxSide: effect.MaxSide}
		key.digest = media[effect.Media].digest()
		if prior, ok := seen[key]; ok {
			duplicates = append(duplicates, [2]int{i, prior})
			stats.Duplicates++
			continue
		}
		seen[key] = i
		task := job{index: i}
		if shared {
			hit, flight, owner := p.cache.claim(key)
			if hit != nil {
				results[i].image = hit
				stats.CacheHits++
				continue
			}
			task.flight = flight
			if !owner {
				waiting = append(waiting, task)
				continue
			}
		}
		owners = append(owners, task)
		work = append(work, effect)
	}
	if len(work) > 0 {
		// Publish each result immediately so a request for one image never
		// waits for unrelated images in the same owner's batch.
		publish := func(i int, image *encodedImage) {
			if f := owners[i].flight; f != nil {
				p.cache.publish(f, image)
			}
		}
		for i, result := range p.reencode(ctx, media, work, publish) {
			results[owners[i].index] = result
		}
	}
	for _, task := range waiting {
		i := task.index
		select {
		case <-ctx.Done():
			results[i].err = ctx.Err()
		case <-task.flight.done:
			if task.flight.image != nil {
				results[i].image = task.flight.image
				stats.Coalesced++
			} else {
				results[i] = p.reencode(ctx, media, effects[i:i+1], nil)[0]
			}
		}
	}
	for _, pair := range duplicates {
		results[pair[0]] = results[pair[1]]
	}
	return results
}
