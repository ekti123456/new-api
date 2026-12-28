package imagewire

import (
	"container/list"
	"crypto/sha256"
	"net/http"
	"strings"
	"sync"
	"time"
)

type fingerprint struct {
	scope Scope
	sum   [32]byte
}
type known struct {
	key   fingerprint
	link  ref
	until time.Time
}

// Sender remembers opaque receipts, never images. It may be shared by callers.
type Sender struct {
	mu    sync.Mutex
	keys  map[fingerprint]*list.Element
	order list.List
	max   int
	ttl   time.Duration
}

func NewSender(capacity int, ttl time.Duration) *Sender {
	if capacity <= 0 || ttl <= 0 {
		return nil
	}
	return &Sender{keys: make(map[fingerprint]*list.Element), max: capacity, ttl: ttl}
}
func (s *Sender) prune(now time.Time) {
	for s.order.Len() > 0 {
		f := s.order.Front()
		k := f.Value.(known)
		if k.until.After(now) && len(s.keys) <= s.max {
			return
		}
		s.order.Remove(f)
		delete(s.keys, k.key)
	}
}

type Plan struct {
	sender  *Sender
	keys    []fingerprint
	images  Images
	offer   string
	wire    []byte
	started time.Time
}

func (s *Sender) Prepare(scope Scope, body []byte) *Plan {
	if s == nil || scope == (Scope{}) {
		return nil
	}
	images := Scan(body)
	if len(images.spans) == 0 {
		return nil
	}
	p := &Plan{sender: s, images: images, offer: nonce().String(), started: time.Now()}
	for _, part := range images.spans {
		p.keys = append(p.keys, fingerprint{scope, sha256.Sum256(body[part.start:part.end])})
	}
	s.mu.Lock()
	s.prune(time.Now())
	for i, key := range p.keys {
		if node := s.keys[key]; node != nil {
			sp := &p.images.spans[i]
			sp.link = node.Value.(known).link
			p.images.Reused++
			p.images.ReusedBytes += int64(sp.end - sp.start)
		}
	}
	s.mu.Unlock()
	p.wire = pack(body, p.images)
	return p
}

func (p *Plan) Header(h http.Header) {
	ClearHeaders(h)
	h.Set(Offer, p.offer)
	if p.wire != nil {
		h.Set("Content-Encoding", Encoding)
	}
}
func (p *Plan) Wire() []byte   { return p.wire }
func (p *Plan) Images() Images { return p.images }

// Accept validates an acknowledgement against this exact attempt. An
// unrecognized response is never permission to retry or cache anything.
func (p *Plan) Accept(h http.Header) {
	value, ok := strings.CutPrefix(h.Get(Stored), p.offer+".")
	if !ok || len(h.Values(Stored)) != 1 {
		return
	}
	id, ok := parseReceipt(value)
	if !ok {
		return
	}
	s := p.sender
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !p.started.Add(s.ttl).After(now) {
		return
	}
	for i, key := range p.keys {
		if p.images.spans[i].link != (ref{}) {
			continue
		}
		if prior := s.keys[key]; prior != nil {
			s.order.Remove(prior)
		}
		s.keys[key] = s.order.PushBack(known{key, ref{id, uint16(i)}, now.Add(s.ttl)})
	}
	s.prune(now)
}

// RetryFull accepts only the peer's explicit pre-dispatch miss. The second
// attempt is always the entire original body, never another reference frame.
func (p *Plan) RetryFull(resp *http.Response) bool {
	if p.wire == nil || resp == nil || resp.StatusCode != http.StatusPreconditionRequired || len(resp.Header.Values(Missing)) != 1 || resp.Header.Get(Missing) != p.offer {
		return false
	}
	s := p.sender
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, key := range p.keys {
		if node := s.keys[key]; node != nil && node.Value.(known).link == p.images.spans[i].link {
			delete(s.keys, key)
			s.order.Remove(node)
		}
		p.images.spans[i].link = ref{}
	}
	p.offer = nonce().String()
	p.images.Reused = 0
	p.images.ReusedBytes = 0
	p.wire = nil
	return true
}
