package controller

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPDisconnectBeforeHeadersLogsZeroWritesAndOneReceipt(t *testing.T) {
	f := newResponsesWSBillingTest(t, `tier("base", p * 2 + c * 10)`, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var attempts atomic.Int32
	f.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		// Cancel the gateway's request before releasing the upstream headers.
		cancel()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110}}}`+"\n\ndata: [DONE]\n\n")
	}
	g := gin.New()
	g.POST("/v1/responses", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		Relay(c, types.RelayFormatOpenAIResponses)
	})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	require.EqualValues(t, 1, attempts.Load())
	require.Empty(t, rec.Body.Bytes())
	log := assertResponsesWSAccounting(t, f, []int{150})[0]
	d := gjson.Get(log.Other, "stream_status.delivery")
	assert.Equal(t, "0", d.Get("downstream_bytes").Raw)
	assert.False(t, d.Get("first_downstream_write_at_unix_ms").Exists())
	assert.Equal(t, "skipped", d.Get("terminal_write").Str)
	assert.True(t, d.Get("usage_after_cancel").Bool())
	assert.Equal(t, "upstream", d.Get("usage_source").Str)
	assert.Positive(t, d.Get("client_canceled_at_unix_ms").Int())
	assert.GreaterOrEqual(t, d.Get("usage_drain_started_at_unix_ms").Int(), d.Get("client_canceled_at_unix_ms").Int())
}

// Exercise both HTTP connections, the normal middleware, and real settlement.
// Upstream withholds its terminal event until the gateway observes the socket
// cancellation, so a buffered terminal read before the disconnect cannot pass.
func TestHTTPDisconnectSettlesAfterClientLeaves(t *testing.T) {
	const expr = `tier("base", 50 + p * 2 + c * 10 + cr * 0.2 + cc * 2.5)`
	for _, protocol := range []struct {
		path                    string
		format                  types.RelayFormat
		request, initial, final string
	}{
		{"/v1/responses", types.RelayFormatOpenAIResponses,
			`{"model":"ws-billing","input":"test","stream":true}`,
			`{"type":"response.output_text.delta","delta":"partial"}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":800,"output_tokens":10,"total_tokens":810,"input_tokens_details":{"cached_tokens":600,"cache_write_tokens":80}}}}`},
		{"/v1/chat/completions", types.RelayFormatOpenAI,
			`{"model":"ws-billing","messages":[{"role":"user","content":"test"}],"stream":true}`,
			`{"id":"chat-1","choices":[{"delta":{"content":"partial"}}]}`,
			`{"id":"chat-1","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":800,"completion_tokens":10,"total_tokens":810,"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":80}}}`},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/late=%t", protocol.path, late), func(t *testing.T) {
				f := newResponsesWSBillingTest(t, expr, nil)
				disconnected := make(chan struct{})
				settled := make(chan struct{})
				var attempts atomic.Int32
				f.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
					attempts.Add(1)
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", protocol.initial, protocol.initial)
					w.(http.Flusher).Flush()
					select {
					case <-disconnected:
					case <-r.Context().Done():
						t.Error("gateway abandoned the upstream before the client left")
						return
					case <-time.After(5 * time.Second):
						t.Error("gateway never observed the disconnect")
						return
					}
					if late {
						_, _ = fmt.Fprintf(w, "data: %s\n\n", protocol.final)
					}
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}
				g := gin.New()
				g.Use(middleware.RequestId(), func(c *gin.Context) {
					defer close(settled)
					stop := context.AfterFunc(c.Request.Context(), func() { close(disconnected) })
					defer stop()
					defer common.CleanupBodyStorage(c)
					c.Next()
				})
				g.POST(protocol.path, middleware.TokenAuth(), middleware.ModelRequestConcurrencyLimit(), middleware.Distribute(), func(c *gin.Context) {
					Relay(c, protocol.format)
				})
				server := httptest.NewServer(g)
				defer server.Close()
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, "POST", server.URL+protocol.path, strings.NewReader(protocol.request))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
				req.Header.Set("Content-Type", "application/json")
				res, err := server.Client().Do(req)
				require.NoError(t, err)
				defer res.Body.Close()
				require.Equal(t, 200, res.StatusCode)
				reader := bufio.NewReader(res.Body)
				for {
					line, err := reader.ReadString('\n')
					require.NoError(t, err)
					if strings.Contains(line, "partial") {
						break
					}
				}
				cancel()
				_ = res.Body.Close()
				select {
				case <-settled:
				case <-time.After(7 * time.Second):
					t.Fatal("gateway did not finish settlement")
				}
				require.EqualValues(t, 1, attempts.Load())
				want := 0
				if late {
					want = 355
				}
				log := assertResponsesWSAccounting(t, f, []int{want})[0]
				require.NotEmpty(t, log.RequestId)
				assert.Equal(t, !late, gjson.Get(log.Other, "usage_pending_review").Bool())
				assert.Equal(t, "client_gone", gjson.Get(log.Other, "stream_status.end_reason").String())
				assert.Positive(t, gjson.Get(log.Other, "stream_status.delivery.client_canceled_at_unix_ms").Int())
				assert.Positive(t, gjson.Get(log.Other, "stream_status.delivery.downstream_bytes").Int())
				assert.Positive(t, gjson.Get(log.Other, "stream_status.delivery.first_downstream_write_at_unix_ms").Int())
				if late {
					assert.True(t, gjson.Get(log.Other, "stream_status.delivery.usage_after_cancel").Bool())
					assert.Positive(t, gjson.Get(log.Other, "stream_status.delivery.usage_drain_started_at_unix_ms").Int())
					assert.Equal(t, 800, log.PromptTokens)
					assert.Equal(t, 10, log.CompletionTokens)
					assert.EqualValues(t, 600, gjson.Get(log.Other, "cache_tokens").Int())
					assert.EqualValues(t, 80, gjson.Get(log.Other, "cache_write_tokens").Int())
				} else {
					assert.Contains(t, log.Content, "待核对")
					assert.Zero(t, log.PromptTokens)
					assert.Zero(t, log.CompletionTokens)
				}
			})
		}
	}
}
