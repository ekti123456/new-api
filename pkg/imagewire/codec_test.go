package imagewire

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func bodyWith(images ...string) []byte {
	chunks := make([]string, len(images))
	for i, img := range images {
		chunks[i] = `{"type": "input_image", "image_url":"data:image/png;base64,` + img + `","detail":"high"}`
	}
	return []byte(" \n" + `{ "input":[{"role":"user","content":[{"type":"input_text","text":"保持顺序"},` + strings.Join(chunks, ",") + `]},{"type":"function_call_output","call_id":"x","output":[` + chunks[0] + `]}], "model":"local" }` + "\t")
}

func TestRestorePreservesWireAndAnAdditionalImage(t *testing.T) {
	scope := NewScope("a", "bc")
	require.NotEqual(t, scope, NewScope("ab", "c"))
	box := NewCache(1<<20, time.Minute)
	sender := NewSender(32, time.Minute)
	a, b := strings.Repeat("a", 9000), strings.Repeat("b", 9000)
	first := bodyWith(a)
	plan := sender.Prepare(scope, first)
	require.NotNil(t, plan)
	require.Nil(t, plan.Wire())
	require.Equal(t, 2, plan.Images().Count())
	h := http.Header{}
	plan.Header(h)
	h.Set(Stored, box.Store(scope, h.Get(Offer), first, Scan(first)))
	plan.Accept(h)
	for _, contents := range [][]string{{a, b}, {b, a}, {b, a, a}} {
		full := bodyWith(contents...)
		p := sender.Prepare(scope, full)
		require.NotNil(t, p.Wire())
		require.Less(t, len(p.Wire()), len(full))
		restored, images, err := box.Restore(scope, p.Wire(), len(full))
		require.NoError(t, err)
		require.True(t, bytes.Equal(full, restored))
		p.Header(h)
		h.Set(Stored, box.Store(scope, h.Get(Offer), restored, images))
		p.Accept(h)
	}
	require.Nil(t, sender.Prepare(NewScope("other"), first).Wire())
}
func TestReceiverLimitsAndMiss(t *testing.T) {
	scope := NewScope("one")
	body := bodyWith(strings.Repeat("d", 5400))
	box := NewCache(1<<20, time.Minute)
	s := NewSender(8, time.Minute)
	offer := s.Prepare(scope, body)
	ack := box.Store(scope, offer.offer, body, Scan(body))
	require.NotEmpty(t, ack)
	offer.Accept(http.Header{Stored: []string{ack}})
	plan := s.Prepare(scope, body)
	wire := plan.Wire()
	require.Greater(t, len(wire), headerSize)
	_, _, err := box.Restore(NewScope("two"), wire, len(body))
	require.ErrorIs(t, err, ErrMiss)
	_, _, err = box.Restore(scope, wire, len(body)-1)
	require.ErrorIs(t, err, ErrLarge)
	for _, bad := range []int{0, 8, 40, headerSize, headerSize + 5, len(wire) - 1} {
		forged := bytes.Clone(wire)
		forged[bad] ^= 1
		_, _, err := box.Restore(scope, forged, len(body))
		require.Error(t, err)
	}
	forged := bytes.Clone(wire)
	binary.BigEndian.PutUint32(forged[headerSize:], 0xffffffff)
	_, _, err = box.Restore(scope, forged, len(body))
	require.Error(t, err)
	miss := &http.Response{StatusCode: 428, Header: http.Header{Missing: []string{"other"}}}
	require.False(t, plan.RetryFull(miss))
	miss.Header.Set(Missing, plan.offer)
	miss.StatusCode = 502
	require.False(t, plan.RetryFull(miss))
	miss.StatusCode = 428
	require.True(t, plan.RetryFull(miss))
	require.False(t, plan.RetryFull(miss))
	require.Nil(t, plan.Wire())
	require.Nil(t, s.Prepare(scope, body).Wire())
	require.Empty(t, NewCache(100, time.Minute).Store(scope, offer.offer, body, Scan(body)))
}
