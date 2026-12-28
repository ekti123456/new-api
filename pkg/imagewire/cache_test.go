package imagewire

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBoundedRetentionAndIsolation(t *testing.T) {
	scope := NewScope("a")
	s := NewSender(1, time.Minute)
	// Two identical image strings in different input slots.
	data := bodyWith(strings.Repeat("b", 5000))
	cache := NewCache(11000, time.Minute)
	p := s.Prepare(scope, data)
	ack := cache.Store(scope, p.offer, data, p.Images())
	require.NotEmpty(t, ack)
	p.Accept(http.Header{Stored: []string{ack}})
	wire := s.Prepare(scope, data).Wire()
	require.NotEmpty(t, wire)
	require.LessOrEqual(t, cache.used, cache.limit)
	other := bodyWith(strings.Repeat("c", 5000))
	require.NotEmpty(t, cache.Store(scope, p.offer, other, Scan(other)))
	_, _, err := cache.Restore(scope, wire, len(data))
	require.ErrorIs(t, err, ErrMiss)
	ttl := NewCache(11000, 10*time.Millisecond)
	require.NotEmpty(t, ttl.Store(scope, p.offer, data, Scan(data)))
	require.Eventually(t, func() bool {
		ttl.mu.Lock()
		defer ttl.mu.Unlock()
		return ttl.used == 0 && len(ttl.entries) == 0 && ttl.fifo.Len() == 0 && ttl.timer == nil
	}, time.Second, time.Millisecond)
	for _, limit := range []string{"0", "-1", "garbage", "4097"} {
		t.Setenv("ACCODE_IMAGE_CACHE_MIB", limit)
		require.Nil(t, ConfiguredCache())
	}
}

func TestConcurrentImageReadersAndEvictions(t *testing.T) {
	c := NewCache(75000, time.Minute)
	s := NewSender(32, time.Minute)
	var workers sync.WaitGroup
	for i := 0; i < 12; i++ {
		workers.Go(func() {
			body := bodyWith(strings.Repeat(string(rune('a'+i%8)), 5500))
			scope := NewScope("test", string(rune('a'+i%3)))
			for range 15 {
				p := s.Prepare(scope, body)
				if p.Wire() != nil {
					raw, _, err := c.Restore(scope, p.Wire(), len(body))
					if errors.Is(err, ErrMiss) {
						p.RetryFull(&http.Response{StatusCode: 428, Header: http.Header{Missing: []string{p.offer}}})
					} else if err != nil || !bytes.Equal(raw, body) {
						t.Errorf("cache returned inconsistent bytes")
						return
					}
				}
				ack := c.Store(scope, p.offer, body, p.Images())
				if ack != "" {
					p.Accept(http.Header{Stored: []string{ack}})
				}
			}
		})
	}
	workers.Wait()
	require.LessOrEqual(t, c.used, c.limit)
	require.LessOrEqual(t, len(s.keys), s.max)
}

func TestImageExchangeNeverRetriesAmbiguousResponses(t *testing.T) {
	body := bodyWith(strings.Repeat("x", 8192))
	scope := NewScope("session")
	for _, mode := range []string{"unmatched", "server error", "malformed", "disconnect", "canceled", "miss twice"} {
		t.Run(mode, func(t *testing.T) {
			s := NewSender(8, time.Minute)
			c := NewCache(1<<20, time.Minute)
			first := s.Prepare(scope, body)
			first.Accept(http.Header{Stored: []string{c.Store(scope, first.offer, body, first.images)}})
			p := s.Prepare(scope, body)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", "https://origin.test/v1/responses", bytes.NewReader(body))
			require.NoError(t, err)
			sends := 0
			resp, miss, err := p.Exchange(req, func(attempt *http.Request) (*http.Response, error) {
				sends++
				defer attempt.Body.Close()
				r := &http.Response{StatusCode: 428, Header: http.Header{Missing: []string{attempt.Header.Get(Offer)}}, Body: http.NoBody}
				switch mode {
				case "unmatched":
					r.Header.Set(Missing, "not-this-request")
				case "server error":
					r.StatusCode = 500
				case "malformed":
					r.Header.Add(Missing, attempt.Header.Get(Offer))
				case "disconnect":
					return nil, io.ErrUnexpectedEOF
				case "canceled":
					cancel()
				}
				return r, nil
			})
			require.Empty(t, req.Header.Get(Offer))
			if resp != nil {
				require.Empty(t, resp.Header.Get(Missing))
			}
			if mode == "canceled" {
				require.ErrorIs(t, err, context.Canceled)
			}
			if mode == "disconnect" {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			}
			if mode == "miss twice" {
				require.True(t, miss)
				require.Equal(t, 2, sends)
			} else {
				require.Equal(t, 1, sends)
			}
		})
	}
}

func TestMalformedFramesAndIrrelevantURLs(t *testing.T) {
	data := bodyWith(strings.Repeat("b", 8192))
	c := NewCache(1<<20, time.Minute)
	s := NewSender(4, time.Minute)
	scope := NewScope("test")
	plan := s.Prepare(scope, data)
	plan.Accept(http.Header{Stored: []string{c.Store(scope, plan.offer, data, plan.Images())}})
	wire := s.Prepare(scope, data).Wire()
	for _, length := range []int{0, 1, headerSize - 1, headerSize, headerSize + 2*entrySize - 1, len(wire) - 1} {
		_, _, err := c.Restore(scope, wire[:length], len(data))
		require.Error(t, err)
	}
	dupe := bytes.Clone(wire)
	binary.BigEndian.PutUint32(dupe[headerSize+entrySize:], binary.BigEndian.Uint32(dupe[headerSize:]))
	_, _, err := c.Restore(scope, dupe, len(data))
	require.ErrorIs(t, err, ErrCorrupt)
	for _, bad := range [][]byte{
		bytes.ReplaceAll(data, []byte("input_image"), []byte("input_file")),
		bytes.ReplaceAll(data, []byte("data:image/"), []byte("https://cdn.example/")),
		bytes.ReplaceAll(data, []byte("image_url"), []byte("text")),
		bytes.ReplaceAll(data, []byte(`"input"`), []byte(`"input":[],"input"`)),
		append(bytes.Clone(data), 'n'),
	} {
		require.Nil(t, s.Prepare(scope, bad))
	}
}

func BenchmarkHistoryImage(b *testing.B) {
	data := bodyWith(strings.Repeat("z", 4<<20))
	scope := NewScope("session")
	c := NewCache(32<<20, time.Minute)
	s := NewSender(128, time.Minute)
	p := s.Prepare(scope, data)
	p.Accept(http.Header{Stored: []string{c.Store(scope, p.offer, data, p.images)}})
	wire := s.Prepare(scope, data).Wire()
	for _, name := range []string{"scan", "prepare", "restore"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				switch name {
				case "scan":
					Scan(data)
				case "prepare":
					s.Prepare(scope, data)
				case "restore":
					_, _, _ = c.Restore(scope, wire, len(data))
				}
			}
		})
	}
}
