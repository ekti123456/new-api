package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/stretchr/testify/require"
)

func TestLoopbackImageRelay(t *testing.T) {
	const stream = "event: response.completed\ndata: {\"response\":{\"status\":\"completed\"}}\n\n"
	body := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("x", 32768) + `"}]}]}`)
	var mu sync.Mutex
	var sizes []int
	calls := 0
	store := imagewire.NewCache(2<<20, time.Minute)
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Authorization") != "Bearer local-test" {
			w.WriteHeader(401)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		sizes = append(sizes, len(raw))
		if len(sizes) == 3 {
			store = imagewire.NewCache(2<<20, time.Minute)
		}
		scope := imagewire.ClientScope(r.Header, "server")
		offer := r.Header.Get(imagewire.Offer)
		if r.Header.Get("Content-Encoding") == imagewire.Encoding {
			raw, _, err = store.Restore(scope, raw, 1<<20)
			if err == imagewire.ErrMiss {
				w.Header().Set(imagewire.Missing, offer)
				http.Error(w, "missing", 428)
				return
			}
		}
		if !bytes.Equal(raw, body) {
			w.WriteHeader(400)
			return
		}
		if len(sizes) <= 5 {
			if ack := store.Store(scope, offer, raw, imagewire.Scan(raw)); ack != "" {
				w.Header().Set(imagewire.Stored, ack)
			}
		}
		calls++
		w.Header().Set("Set-Cookie", "unused=snapshot")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, stream)
	}))
	defer peer.Close()
	origin, err := gateway(peer.URL + "/")
	require.NoError(t, err)
	local := httptest.NewUnstartedServer(nil)
	local.Config.Handler = relayHandler(local.Listener.Addr().String(), origin, peer.Client().Transport)
	local.Start()
	defer local.Close()
	for _, id := range []string{"A", "A", "A", "A", "old", "old"} {
		req, err := http.NewRequest("POST", local.URL+"/v1/responses", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer local-test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Session-Id", id)
		req.Header.Set("Cookie", "not-for-gateway=1")
		resp, err := local.Client().Do(req)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode, string(data))
		require.Equal(t, stream, string(data))
		require.Empty(t, resp.Header.Get(imagewire.Stored))
		require.Empty(t, resp.Header.Get("Set-Cookie"))
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, sizes, 7)
	require.Equal(t, 6, calls)
	require.Less(t, sizes[1], 240)
	require.Equal(t, []int{len(body), sizes[1], sizes[1], len(body), sizes[1], len(body), len(body)}, sizes)
	t.Logf("normal client, cache eviction and unsupported gateway: %v; dispatches=%d", sizes, calls)
}

func TestRelayRejectsOtherOriginsAndRoutes(t *testing.T) {
	for _, target := range []string{"", "http://gateway.test", "https://test@host.test", "https://host.test/a", "https://host.test/?q=1", "https://host.test/#bad"} {
		_, err := gateway(target)
		require.Error(t, err)
	}
	u, err := gateway("https://gateway.invalid")
	require.NoError(t, err)
	const addr = "127.0.0.1:18470"
	h := relayHandler(addr, u, nil)
	for _, tc := range []struct {
		host, path, origin, remote string
		status                     int
	}{
		{"invalid", "/v1/responses", "", "127.0.0.1:8888", 403},
		{addr, "/v1/responses", "https://host.invalid", "127.0.0.1:8888", 403},
		{addr, "/v1/responses", "", "192.0.2.1:8888", 403},
		{addr, "/v1/responses", "", "127.0.0.1:8888", 401},
		{addr, "/api/status", "", "127.0.0.1:8888", 404},
	} {
		r := httptest.NewRequest("POST", tc.path, nil)
		r.Host, r.RemoteAddr = tc.host, tc.remote
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code)
	}
}
