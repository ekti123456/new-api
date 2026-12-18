package openai

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newResponsesChatTestContext(t *testing.T, body string, isStream bool) (*gin.Context, *httptest.ResponseRecorder, *http.Response, *relaycommon.RelayInfo) {
	t.Helper()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set(common.RequestIdKey, "responses-test")

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}
	info := &relaycommon.RelayInfo{
		ChannelMeta:        &relaycommon.ChannelMeta{UpstreamModelName: "gpt-test"},
		IsStream:           isStream,
		RelayFormat:        types.RelayFormatOpenAI,
		ShouldIncludeUsage: true,
		DisablePing:        true,
	}
	return c, recorder, resp, info
}

func TestOaiResponsesToChatStreamHandlerConvertsSSEOrderAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-test","created_at":1710000000}}`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"q\":\"x\"}"}`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)

	usage, err := OaiResponsesToChatStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 2, usage.PromptTokens)
	require.Equal(t, 3, usage.CompletionTokens)
	require.Equal(t, 5, usage.TotalTokens)

	got := recorder.Body.String()
	require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	require.Contains(t, got, `"role":"assistant"`)
	require.Contains(t, got, `"content":"hello"`)
	require.Contains(t, got, `"name":"lookup"`)
	require.Contains(t, got, `"arguments":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `"finish_reason":"tool_calls"`)
	require.Contains(t, got, `"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5`)
	require.Contains(t, got, `data: [DONE]`)
	requireOrderedSubstrings(t, got,
		`"role":"assistant"`,
		`"content":"hello"`,
		`"name":"lookup"`,
		`"arguments":"{\"q\":\"x\"}"`,
		`"finish_reason":"tool_calls"`,
		`"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5`,
		`data: [DONE]`,
	)
}

func TestOaiResponsesToChatStreamHandlerConvertsClaudeSSETerminalsAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-test","created_at":1710000000}}`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	info.RelayFormat = types.RelayFormatClaude

	usage, err := OaiResponsesToChatStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	assert.Equal(t, 2, usage.PromptTokens)
	assert.Equal(t, 3, usage.CompletionTokens)
	assert.Equal(t, 5, usage.TotalTokens)

	got := recorder.Body.String()
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Equal(t, 1, strings.Count(got, "event: message_start\n"))
	assert.Equal(t, 1, strings.Count(got, "event: content_block_stop\n"))
	assert.Equal(t, 1, strings.Count(got, "event: message_delta\n"))
	assert.Equal(t, 1, strings.Count(got, "event: message_stop\n"))

	messageDeltaFrame := ""
	for _, frame := range strings.Split(got, "\n\n") {
		if strings.HasPrefix(frame, "event: message_delta\n") {
			messageDeltaFrame = frame
			break
		}
	}
	require.NotEmpty(t, messageDeltaFrame)
	assert.Contains(t, messageDeltaFrame, `"type":"message_delta"`)
	assert.Contains(t, messageDeltaFrame, `"stop_reason":"end_turn"`)
	assert.Contains(t, messageDeltaFrame, `"input_tokens":2`)
	assert.Contains(t, messageDeltaFrame, `"output_tokens":3`)
	requireOrderedSubstrings(t, got,
		"event: message_start\n",
		"event: content_block_stop\n",
		"event: message_delta\n",
		"event: message_stop\n",
	)
}

func TestOaiResponsesToChatBufferedStreamHandlerReturnsJSONFromSSE(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	body := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"buffered text"}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"q\":\"x\"}"}`,
		`data: {"type":"response.done","response":{"model":"gpt-test","status":"completed","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, false)

	usage, err := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 3, usage.TotalTokens)

	got := recorder.Body.String()
	require.NotContains(t, got, `data:`)
	require.Contains(t, got, `"object":"chat.completion"`)
	require.Contains(t, got, `"content":"buffered text"`)
	require.Contains(t, got, `"name":"lookup"`)
	require.Contains(t, got, `"arguments":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `"finish_reason":"tool_calls"`)
}

func TestOaiChatToResponsesStreamHandlerConvertsSSEOrderAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":\"x\"}"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	usage, err := OaiChatToResponsesStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 2, usage.PromptTokens)
	require.Equal(t, 3, usage.CompletionTokens)
	require.Equal(t, 5, usage.TotalTokens)

	got := recorder.Body.String()
	require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	require.Contains(t, got, `event: response.created`)
	require.Contains(t, got, `event: response.output_text.delta`)
	require.Contains(t, got, `"delta":"hello"`)
	require.Contains(t, got, `event: response.function_call_arguments.delta`)
	require.Contains(t, got, `"delta":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `event: response.completed`)
	require.Contains(t, got, `"input_tokens":2`)
	require.Contains(t, got, `"output_tokens":3`)
	requireOrderedSubstrings(t, got,
		`event: response.created`,
		`event: response.output_item.added`,
		`event: response.output_text.delta`,
		`event: response.output_item.added`,
		`event: response.function_call_arguments.delta`,
		`event: response.output_text.done`,
		`event: response.function_call_arguments.done`,
		`event: response.completed`,
	)
}

func requireOrderedSubstrings(t *testing.T, s string, parts ...string) {
	t.Helper()

	offset := 0
	for _, part := range parts {
		idx := strings.Index(s[offset:], part)
		require.NotEqualf(t, -1, idx, "missing %q after byte offset %d", part, offset)
		offset += idx + len(part)
	}
}

func TestResponsesToChatDoesNotFinishInterruptedThinking(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	const thinking = "data: " + `{"type":"response.reasoning_summary_text.delta","delta":"summary"}` + "\n\n"
	for _, tc := range []struct{ name, event, code string }{
		{"nested failure", `{"type":"response.failed","response":{"status":"failed","error":{"code":"quota","message":"Limit reached"}}}`, "quota"},
		{"top-level error", `{"type":"error","code":"rate_limited","message":"Limit reached"}`, "rate_limited"},
		{"nested error event", `{"type":"error","error":{"code":"too_busy","message":"Limit reached"}}`, "too_busy"},
		{"eof", "", "upstream_stream_break"},
		{"sentinel without terminal", "[DONE]", "upstream_stream_break"},
	} {
		for _, withThinking := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/started=%t", tc.name, withThinking), func(t *testing.T) {
				body := ""
				if withThinking {
					body = thinking
				}
				if tc.event != "" {
					body += "data: " + tc.event + "\n\n"
				}
				c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
				info.SetEstimatePromptTokens(15)
				usage, err := OaiResponsesToChatStreamHandler(c, info, resp)
				if withThinking && tc.code == "upstream_stream_break" {
					require.Nil(t, err)
					require.NotNil(t, usage)
					assert.True(t, info.UsagePendingReview)
					assert.Zero(t, usage.PromptTokens)
					assert.Zero(t, usage.CompletionTokens)
					assert.Equal(t, 1, strings.Count(recorder.Body.String(), `"code":"upstream_stream_break"`))
				} else {
					require.NotNil(t, err)
					assert.Equal(t, tc.code, err.ToOpenAIError().Code)
					assert.Nil(t, usage)
				}
				assert.Equal(t, withThinking, c.Writer.Written())
				if withThinking {
					assert.Contains(t, recorder.Body.String(), `"reasoning_content":"summary"`)
				}
				assert.NotContains(t, recorder.Body.String(), `"finish_reason":"stop"`)
				assert.NotContains(t, recorder.Body.String(), "data: [DONE]")
			})
		}
	}
}

func TestResponsesToChatInterruptRejectsProvisionalUsageAndIgnoresPreambleOnly(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	const reported = `data: {"type":"response.created","response":{"usage":{"input_tokens":6,"output_tokens":2,"total_tokens":8}}}`
	const created = `data: {"type":"response.created","response":{"status":"in_progress"}}`
	for _, tc := range []struct {
		event       string
		provisional bool
	}{
		{reported, true},
		{created, false},
	} {
		c, recorder, resp, info := newResponsesChatTestContext(t, tc.event+"\n\n", true)
		info.SetEstimatePromptTokens(15)
		usage, failure := OaiResponsesToChatStreamHandler(c, info, resp)
		require.True(t, c.Writer.Written())
		if !tc.provisional {
			require.NotNil(t, failure)
			assert.Nil(t, usage)
			assert.NotContains(t, recorder.Body.String(), "upstream_stream_break")
		} else {
			require.Nil(t, failure)
			require.NotNil(t, usage)
			assert.Zero(t, usage.TotalTokens)
			assert.True(t, info.UsagePendingReview)
			assert.Equal(t, 1, strings.Count(recorder.Body.String(), "upstream_stream_break"))
		}
	}
}

func TestResponsesJSONUnverifiedAndZeroReceipts(t *testing.T) {
	for _, tc := range []struct {
		name, fields                     string
		pending                          bool
		wantInput, wantOutput, wantCache int
	}{
		{"completed explicit zero", `"status":"completed","usage":{"input_tokens":0,"output_tokens":0}`, false, 0, 0, 0},
		{"partial count", `"status":"incomplete","usage":{"input_tokens":9545}`, true, 0, 0, 0},
		{"interrupted", `"status":"incomplete","usage":null`, true, 0, 0, 0},
		{"cancelled", `"status":"cancelled"`, true, 0, 0, 0},
		{"completed cached", `"status":"completed","usage":{"input_tokens":9545,"output_tokens":5,"total_tokens":9550,"input_tokens_details":{"cached_tokens":8704}}`, false, 9545, 5, 8704},
	} {
		for _, asChat := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/chat=%v", tc.name, asChat), func(t *testing.T) {
				body := `{"id":"resp-test","model":"gpt-test","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial reply"}]}],` + tc.fields + "}"
				c, recorder, resp, info := newResponsesChatTestContext(t, body, false)
				resp.Header.Set("Content-Type", "application/json")
				info.SetEstimatePromptTokens(9545)
				h := OaiResponsesHandler
				if asChat {
					h = OaiResponsesToChatHandler
				} else {
					info.RelayFormat = types.RelayFormatOpenAIResponses
				}
				usage, failure := h(c, info, resp)
				require.Nil(t, failure)
				require.NotNil(t, usage)
				assert.Contains(t, recorder.Body.String(), "partial reply")
				assert.Equal(t, tc.pending, info.UsagePendingReview)
				assert.Equal(t, tc.wantInput, usage.PromptTokens)
				assert.Equal(t, tc.wantOutput, usage.CompletionTokens)
				assert.Equal(t, tc.wantCache, usage.PromptTokensDetails.CachedTokens)
			})
		}
	}
}
