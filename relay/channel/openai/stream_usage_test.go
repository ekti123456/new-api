package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cancelOnStreamFlush struct {
	gin.ResponseWriter
	cancel  context.CancelFunc
	flushes int
}

func (w *cancelOnStreamFlush) Flush() {
	w.flushes++
	w.ResponseWriter.Flush()
	w.cancel()
}

func TestHTTPStreamDisconnectUsage(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	type handler func(*gin.Context, *relaycommon.RelayInfo, *http.Response) (*dto.Usage, *types.NewAPIError)
	const chatDelta = `{"id":"chat_1","choices":[{"index":0,"delta":{"content":"short text"}}]}`
	const chatFinal = `{"id":"chat_1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":80,"cache_write_tokens":4}}}`
	const separate = `{"id":"chat_1","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":80,"cache_write_tokens":4}}}`
	const created = `{"type":"response.created","response":{"id":"resp_1","model":"test","status":"in_progress"}}`
	const responseFinal = `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":100,"output_tokens":7,"total_tokens":107,"input_tokens_details":{"cached_tokens":80,"cache_write_tokens":4}}}}`
	const tool = `{"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws_1","status":"completed"}}`
	for _, tc := range []struct {
		name                string
		handler             handler
		first, last         string
		pending, zero, tool bool
	}{
		{name: "chat with finish usage", handler: OaiStreamHandler, first: chatDelta, last: chatFinal},
		{name: "chat separate usage", handler: OaiStreamHandler, first: chatDelta, last: separate},
		{name: "chat missing usage", handler: OaiStreamHandler, first: chatDelta, last: "[DONE]", pending: true},
		{name: "chat provisional counts", handler: OaiStreamHandler, first: chatDelta, last: `{"choices":[{"delta":{}}],"usage":{"prompt_tokens":51,"completion_tokens":1}}`, pending: true},
		{name: "chat zero", handler: OaiStreamHandler, first: chatDelta, last: `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`, zero: true},
		{name: "chat different response", handler: OaiStreamHandler, first: chatDelta, last: strings.ReplaceAll(chatFinal, "chat_1", "chat_2"), pending: true},
		{name: "responses cache", handler: OaiResponsesStreamHandler, first: created, last: responseFinal},
		{name: "responses different response", handler: OaiResponsesStreamHandler, first: created, last: strings.ReplaceAll(responseFinal, "resp_1", "resp_2"), pending: true},
		{name: "responses incomplete", handler: OaiResponsesStreamHandler, first: created, last: strings.ReplaceAll(responseFinal, "completed", "incomplete")},
		{name: "responses unknown status and missing count", handler: OaiResponsesStreamHandler, first: created, last: `{"type":"response.incomplete","response":{"status":"secret-value","incomplete_details":{"reason":"secret-value"},"usage":{"input_tokens":19}}}`, pending: true},
		{name: "responses confirmed tool only", handler: OaiResponsesStreamHandler, first: tool, last: `{"type":"response.completed","response":{"status":"completed","usage":null}}`, pending: true, tool: true},
		{name: "responses missing usage", handler: OaiResponsesStreamHandler, first: `{"type":"response.output_text.delta","delta":"hello"}`, last: "[DONE]", pending: true},
		{name: "responses via chat", handler: OaiChatToResponsesStreamHandler, first: chatDelta, last: separate},
		{name: "chat via responses", handler: OaiResponsesToChatStreamHandler, first: created, last: responseFinal},
		{name: "converted response missing usage", handler: OaiChatToResponsesStreamHandler, first: chatDelta, last: "[DONE]", pending: true},
		{name: "converted chat missing usage", handler: OaiResponsesToChatStreamHandler, first: created, last: "[DONE]", pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, "", true)
			requestCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.Request = c.Request.WithContext(requestCtx)
			writer := &cancelOnStreamFlush{ResponseWriter: c.Writer, cancel: cancel}
			c.Writer = writer
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.SetEstimatePromptTokens(207179)
			reader, upstream := io.Pipe()
			defer reader.Close()
			defer upstream.Close()
			resp.Body = reader
			written := make(chan error, 1)
			go func() {
				defer upstream.Close()
				// The Chat handler buffers one chunk before writing the first.
				first := "data: " + tc.first + "\n\n"
				if tc.first == chatDelta {
					first += first
				}
				if _, err := io.WriteString(upstream, first); err != nil {
					written <- err
					return
				}
				select {
				case <-requestCtx.Done():
				case <-time.After(2 * time.Second):
					written <- context.DeadlineExceeded
					return
				}
				// The upstream may still be producing output and tool calls.
				// Neither can be forwarded or billed as an additional tool.
				_, err := io.WriteString(upstream, "data: "+`{"type":"response.output_text.delta","delta":"late-private-content"}`+"\n\ndata: "+tool+"\n\ndata: "+tc.last+"\n\n")
				written <- err
			}()
			usage, apiErr := tc.handler(c, info, resp)
			require.NoError(t, <-written)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			require.ErrorIs(t, requestCtx.Err(), context.Canceled)
			assert.Equal(t, 1, writer.flushes)
			assert.NotContains(t, recorder.Body.String(), "late-private-content")
			assert.NotContains(t, recorder.Body.String(), "cached_tokens")
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
			assert.False(t, common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens))
			d := info.StreamStatus.DeliverySnapshot()
			assert.Positive(t, d.ClientCanceledAt)
			assert.NotContains(t, d.ResponseStatus, "secret-value")
			assert.NotContains(t, d.IncompleteReason, "secret-value")
			assert.Equal(t, !tc.pending, d.UsageAfterCancel)
			if tc.tool {
				require.NotNil(t, info.ResponsesUsageInfo)
				require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolWebSearchPreview)
				assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
			} else if info.ResponsesUsageInfo != nil {
				assert.Empty(t, info.ResponsesUsageInfo.BuiltInTools)
			}
			if tc.pending {
				assert.Equal(t, "missing", d.UsageSource)
			} else {
				assert.Equal(t, "upstream", d.UsageSource)
				assert.Equal(t, "skipped", d.TerminalWrite)
			}
			if tc.pending || tc.zero {
				assert.Zero(t, usage.PromptTokens)
				assert.Zero(t, usage.CompletionTokens)
				assert.Zero(t, usage.TotalTokens)
			} else {
				assert.Equal(t, 100, usage.PromptTokens)
				assert.Equal(t, 7, usage.CompletionTokens)
				assert.Equal(t, 80, usage.PromptTokensDetails.CachedTokens)
				assert.Equal(t, 4, usage.PromptTokensDetails.CacheWriteTokens)
			}
		})
	}
}

func TestResponsesDisconnectWaitsForFinalUsageUpToThirtySeconds(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 60
	t.Cleanup(func() { constant.StreamingTimeout = old })

	for _, tc := range []struct {
		name    string
		receipt bool
	}{
		{"late receipt ends wait immediately", true},
		{"more output cannot extend wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, "", true)
				info.RelayMode = relayconstant.RelayModeResponses
				info.RelayFormat = types.RelayFormatOpenAIResponses
				ctx, cancel := context.WithCancel(c.Request.Context())
				defer cancel()
				c.Request = c.Request.WithContext(ctx)
				c.Writer = &cancelOnStreamFlush{ResponseWriter: c.Writer, cancel: cancel}
				reader, upstream := io.Pipe()
				defer upstream.Close()
				resp.Body = reader
				written := make(chan struct{})
				go func() {
					defer close(written)
					_, _ = io.WriteString(upstream, "data: "+`{"type":"response.created","response":{"id":"r","status":"in_progress"}}`+"\n\n")
					<-ctx.Done()
					// Virtual time. Keep the connection open after this event
					// so the receipt or deadline, never EOF, must end the wait.
					time.Sleep(29 * time.Second)
					event := `{"type":"response.output_text.delta","delta":"late"}`
					if tc.receipt {
						event = `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":130862,"output_tokens":224,"total_tokens":131086,"input_tokens_details":{"cached_tokens":130840}}}}`
					}
					_, _ = io.WriteString(upstream, "data: "+event+"\n\n")
				}()
				start := time.Now()
				usage, apiErr := OaiResponsesStreamHandler(c, info, resp)
				elapsed := time.Since(start)
				<-written
				require.Nil(t, apiErr)
				require.NotNil(t, usage)
				assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
				assert.Equal(t, tc.receipt, info.StreamStatus.DeliverySnapshot().UsageAfterCancel)
				assert.Equal(t, !tc.receipt, info.UsagePendingReview)
				assert.NotContains(t, rec.Body.String(), "late")
				assert.NotContains(t, rec.Body.String(), "response.completed")
				if tc.receipt {
					assert.Equal(t, 29*time.Second, elapsed)
					assert.Equal(t, 130862, usage.PromptTokens)
					assert.Equal(t, 224, usage.CompletionTokens)
					assert.Equal(t, 130840, usage.PromptTokensDetails.CachedTokens)
				} else {
					assert.Equal(t, 30*time.Second, elapsed)
					assert.Zero(t, usage.TotalTokens)
				}
			})
		})
	}
}

func TestUnconfirmedResponsesUsageAfterText(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const preamble = "data: " + `{"type":"response.created","response":{"id":"resp_a","status":"in_progress"}}` + "\n\n" +
		"data: " + `{"type":"response.output_text.delta","delta":"partial reply"}` + "\n\n" +
		"data: " + `{"type":"response.output_item.done","item":{"type":"web_search_call","status":"completed"}}` + "\n\n"
	for _, tc := range []struct{ name, last string }{
		{"early EOF", ""},
		{"sentinel", "[DONE]"},
		{"failure", `{"type":"response.failed","response":{"status":"failed","id":"resp_a"}}`},
		{"error", `{"type":"error","message":"failure"}`},
		{"empty receipt", `{"type":"response.failed","response":{"usage":{}}}`},
		{"cancelled", `{"type":"response.cancelled","response":{"status":"cancelled"}}`},
		{"partial receipt", `{"type":"response.incomplete","response":{"usage":{"input_tokens":23000}}}`},
		{"wrong response", `{"type":"response.failed","response":{"id":"resp_b","usage":{"input_tokens":100,"output_tokens":9}}}`},
		{"invalid cache", `{"type":"response.failed","response":{"usage":{"input_tokens":100,"output_tokens":9,"input_tokens_details":{"cached_tokens":101}}}}`},
		{"failed status", `{"type":"response.completed","response":{"status":"failed"}}`},
		{"unknown status", `{"type":"response.done","response":{"status":"queued"}}`},
		{"contradictory state", `{"type":"response.completed","response":{"status":"completed","incomplete_details":{"reason":"limit"}}}`},
		{"error in completion", `{"type":"response.completed","response":{"status":"completed","error":{"code":"partial"}}}`},
		{"estimated", `{"type":"response.done","response":{"usage":{"input_tokens":100,"output_tokens":9,"billing_usage":{"estimated":true}}}}`},
		{"conflicting counts", `{"type":"response.failed","response":{"usage":{"input_tokens":2,"input_tokens":9000,"output_tokens":9}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := preamble
			if tc.last != "" {
				body += "data: " + tc.last + "\n\n"
			}
			c, w, resp, info := newResponsesChatTestContext(t, body, true)
			info.SetEstimatePromptTokens(9545)
			usage, failure := OaiResponsesStreamHandler(c, info, resp)
			require.Nil(t, failure)
			require.NotNil(t, usage)
			assert.True(t, info.UsagePendingReview)
			assert.Equal(t, "missing", info.StreamStatus.DeliverySnapshot().UsageSource)
			assert.Zero(t, usage.PromptTokens)
			assert.Zero(t, usage.CompletionTokens)
			assert.Nil(t, usage.BillingUsage)
			assert.Contains(t, w.Body.String(), "partial reply")
			require.NotNil(t, info.ResponsesUsageInfo)
			require.NotNil(t, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview])
			assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
		})
	}
}

func TestFailedResponseWithFinalUsageKeepsCache(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	body := "data: " + `{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":9545,"output_tokens":97,"input_tokens_details":{"cached_tokens":8704}}}}` + "\n\n"
	c, _, resp, info := newResponsesChatTestContext(t, body, true)
	usage, failure := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, failure)
	require.NotNil(t, usage)
	assert.False(t, info.UsagePendingReview)
	assert.Equal(t, "upstream", info.StreamStatus.DeliverySnapshot().UsageSource)
	assert.Equal(t, 9545, usage.PromptTokens)
	assert.Equal(t, 97, usage.CompletionTokens)
	assert.Equal(t, 8704, usage.PromptTokensDetails.CachedTokens)
}
