package imagewire

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Both independently built gateways pin the same fixture. A change in
// envelope layout or indexing must not silently make a rollout incompatible.
func TestImagesV1GoldenFrame(t *testing.T) {
	const fixture = "41494d3100001063c3c4a034eb3c10df3ca4714f29ca91ffa68cbdf4e995a0f9c4486e8cf123bca000010000004600001018000102030405060708090a0b0c0d0e0f00007b22696e707574223a5b7b22726f6c65223a2275736572222c22636f6e74656e74223a5b7b2274797065223a22696e7075745f696d616765222c22696d6167655f75726c223a7d5d7d5d7d"
	const offer = "000102030405060708090a0b0c0d0e0f"
	data := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("A", 4096) + `"}]}]}`)
	images := Scan(data)
	require.Equal(t, 1, images.Count())
	c := NewCache(1<<20, time.Minute)
	scope := NewScope("contract")
	ack := c.Store(scope, offer, data, images)
	token, ok := strings.CutPrefix(ack, offer+".")
	require.True(t, ok)
	id, ok := parseReceipt(offer)
	require.True(t, ok)
	images.spans[0].link = ref{ticket: id}
	images.Reused = 1
	images.ReusedBytes = int64(images.spans[0].end - images.spans[0].start)
	wire := pack(data, images)
	require.Equal(t, fixture, hex.EncodeToString(wire))
	ticket, ok := parseReceipt(token)
	require.True(t, ok)
	copy(wire[50:66], ticket[:])
	restored, slots, err := c.Restore(scope, wire, 1<<20)
	require.NoError(t, err)
	require.True(t, bytes.Equal(data, restored))
	require.Equal(t, 1, slots.Reused)
}
