package channel

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Run a real HTTP transport over an in-memory connection so both peers and
// the deadline share the same virtual clock. No network or wall clock sleeps.
func streamPipe(t *testing.T) (*http.Client, net.Conn) {
	t.Helper()
	local, upstream := net.Pipe()
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return local, nil
	}}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = local.Close()
		_ = upstream.Close()
	})
	return &http.Client{Transport: transport}, upstream
}

func TestStreamRequestStalledBeforeHeaders(t *testing.T) {
	for _, stage := range []string{"upload", "headers", "parent canceled"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, upstream := streamPipe(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/v1/responses", strings.NewReader("{}"))
				require.NoError(t, err)
				var received string
				if stage != "upload" {
					go func() {
						incoming, readErr := http.ReadRequest(bufio.NewReader(upstream))
						if !assert.NoError(t, readErr) {
							return
						}
						defer incoming.Body.Close()
						data, readErr := io.ReadAll(incoming.Body)
						assert.NoError(t, readErr)
						received = string(data)
						if stage == "parent canceled" {
							cancel()
						}
					}()
				}
				start := time.Now()
				resp, err := doStreamRequest(client, req, 4*time.Minute)
				synctest.Wait()
				require.Nil(t, resp)
				if stage != "upload" {
					assert.Equal(t, "{}", received)
				}
				if stage == "parent canceled" {
					require.ErrorIs(t, err, context.Canceled)
					assert.Equal(t, start, time.Now())
				} else {
					require.ErrorIs(t, err, context.DeadlineExceeded)
					assert.Equal(t, 4*time.Minute, time.Since(start))
				}
				_, err = upstream.Read(make([]byte, 1))
				assert.ErrorIs(t, err, io.EOF)
			})
		})
	}
}

func TestStreamHeaderLimitDoesNotCutOffBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, upstream := streamPipe(t)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://upstream.test/v1/responses", nil)
		require.NoError(t, err)
		go func() {
			incoming, readErr := http.ReadRequest(bufio.NewReader(upstream))
			if !assert.NoError(t, readErr) {
				return
			}
			defer incoming.Body.Close()
			_, writeErr := io.WriteString(upstream, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n")
			if !assert.NoError(t, writeErr) {
				return
			}
			time.Sleep(2 * time.Hour)
			_, writeErr = io.WriteString(upstream, "data: [DONE]\n\n")
			assert.NoError(t, writeErr)
			_ = upstream.Close()
		}()
		resp, err := doStreamRequest(client, req, 4*time.Minute)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "data: [DONE]\n\n", string(data))
		require.NoError(t, resp.Body.Close())
	})
}
