package middleware

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/pkg/imagewire"
)

// Local observation only. This index never authorizes a reference or holds
// image contents. The session tag already includes user and token identity.
type observedImage struct {
	session string
	digest  [32]byte
}
type recentImage struct {
	key observedImage
	at  time.Time
}
type imageHistory struct {
	mu       sync.Mutex
	seen     map[observedImage]*list.Element
	order    list.List
	capacity int
	now      func() time.Time
}

var recentImages = imageHistory{capacity: 100000, now: time.Now}

func (h *imageHistory) observe(session string, raw []byte) (int64, int64) {
	type part struct {
		key  observedImage
		size int64
	}
	var parts []part
	total := imagewire.VisitImages(raw, func(slot imagewire.ImageSlot) {
		if session == "" || len(parts) >= 512 {
			return
		}
		key := observedImage{session, sha256.Sum256(raw[slot.Start:slot.End])}
		parts = append(parts, part{key, int64(slot.Bytes)})
	})
	if len(parts) == 0 {
		return total, 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if h.seen == nil {
		h.seen = make(map[observedImage]*list.Element)
	}
	var repeated int64
	// Count matches with earlier requests only, including every occurrence
	// of a repeated image. Do not treat two copies in a first request as history.
	for _, p := range parts {
		if e := h.seen[p.key]; e != nil && now.Sub(e.Value.(recentImage).at) < imagewire.Lifetime {
			repeated += p.size
		}
	}
	for _, p := range parts {
		if e := h.seen[p.key]; e != nil {
			h.order.Remove(e)
		}
		h.seen[p.key] = h.order.PushBack(recentImage{p.key, now})
		if len(h.seen) > h.capacity {
			delete(h.seen, h.order.Remove(h.order.Front()).(recentImage).key)
		}
	}
	return total, repeated
}
