package openai

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const cachedChatReceipt = `{"prompt_tokens":7630,"completion_tokens":16,"total_tokens":7646,"prompt_tokens_details":{"cached_tokens":5019}}`

func TestMessagesChatReceiptAccounting(t *testing.T) {
	for _, tc := range []struct {
		name, raw           string
		format              types.RelayFormat
		pending, unreported bool
	}{
		{"total includes read", cachedChatReceipt, types.RelayFormatOpenAI, false, false},
		{"all read", strings.Replace(cachedChatReceipt, "5019", "7630", 1), types.RelayFormatOpenAI, false, false},
		{"read and write", strings.Replace(cachedChatReceipt, "5019", `5019,"cache_write_tokens":1200`, 1), types.RelayFormatOpenAI, false, false},
		{"zero read", strings.Replace(cachedChatReceipt, "5019", "0", 1), types.RelayFormatOpenAI, false, false},
		{"missing read", `{"prompt_tokens":7630,"completion_tokens":16}`, types.RelayFormatOpenAI, false, true},
		{"contradiction", strings.Replace(cachedChatReceipt, "5019", "8000", 1), types.RelayFormatClaude, true, false},
		{"partial", `{"prompt_tokens":7630}`, types.RelayFormatClaude, true, false},
		{"legacy split", `{"prompt_tokens":7630,"completion_tokens":16,"claude_cache_creation_5_m_tokens":90}`, types.RelayFormatClaude, false, true},
		{"explicit provider", `{"prompt_tokens":7630,"completion_tokens":16,"usage_semantic":"anthropic"}`, types.RelayFormatClaude, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, resp, info := newResponsesChatTestContext(t, `{"id":"a","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":`+tc.raw+"}", false)
			info.ChannelType = constant.ChannelTypeOpenAI
			info.RelayFormat = types.RelayFormatClaude
			info.InitRequestConversionChain()
			info.CodexBilling = &relaycommon.CodexBillingObservation{}
			info.StreamStatus = relaycommon.NewStreamStatus()
			raw, failure := (&Adaptor{}).DoResponse(c, resp, info)
			require.Nil(t, failure)
			u := raw.(*dto.Usage)
			assert.Equal(t, tc.format, info.GetFinalRequestRelayFormat())
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Equal(t, tc.unreported, u.CacheReadUnreported)
			if tc.pending {
				assert.Zero(t, u.PromptTokens)
				assert.Zero(t, u.CompletionTokens)
				return
			}
			assert.Equal(t, 7630, u.PromptTokens)
			assert.Equal(t, types.RelayFormat(types.RelayFormatClaude), info.RelayFormat)
			wire := gjson.Parse(out.Body.String())
			assert.Equal(t, "message", wire.Get("type").String())
			if tc.raw == cachedChatReceipt {
				assert.EqualValues(t, 7630, wire.Get("usage.input_tokens").Int())
				assert.EqualValues(t, 5019, wire.Get("usage.cache_read_input_tokens").Int())
			}
		})
	}
}

const (
	msgRole  = `{"id":"a","choices":[{"index":0,"delta":{"role":"assistant"}}]}`
	msgText  = `{"id":"a","choices":[{"index":0,"delta":{"content":"hello"}}]}`
	msgEnd   = `{"id":"a","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	msgCount = `{"id":"a","choices":[],"usage":` + cachedChatReceipt + `}`
)

func runChatAsMessages(t *testing.T, frames []string, wrap func(gin.ResponseWriter) gin.ResponseWriter) (*relaycommon.RelayInfo, *dto.Usage, string) {
	t.Helper()
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 20
	t.Cleanup(func() { constant.StreamingTimeout = old })
	c, out, resp, info := newResponsesChatTestContext(t, "data: "+strings.Join(frames, "\n\ndata: ")+"\n\n", true)
	if wrap != nil {
		c.Writer = wrap(c.Writer)
	}
	info.ChannelType = constant.ChannelTypeOpenAI
	info.RelayFormat = types.RelayFormatClaude
	info.InitRequestConversionChain()
	info.EnsureClaudeConvertInfo()
	info.CodexBilling = &relaycommon.CodexBillingObservation{}
	info.SetEstimatePromptTokens(8000)
	raw, failure := (&Adaptor{}).DoResponse(c, resp, info)
	require.Nil(t, failure)
	require.NotNil(t, raw)
	return info, raw.(*dto.Usage), out.Body.String()
}

func TestChatMessagesVerifiedTerminal(t *testing.T) {
	const tools = `{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"tc0","type":"function","function":{"name":"first","arguments":"{}"}},{"index":1,"id":"tc1","type":"function","function":{"name":"second","arguments":"{}"}}]}}]}`
	const single = `{"id":"a","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}],"usage":` + cachedChatReceipt + `}`
	const reason = `{"id":"a","choices":[{"index":0,"delta":{"reasoning_content":"thinking"}}]}`
	for _, tc := range []struct {
		name       string
		frames     []string
		stop, text string
		blocks     int
	}{
		{"single with usage", []string{single}, "end_turn", "hello", 1},
		{"short", []string{msgText, msgEnd, msgCount}, "end_turn", "hello", 1},
		{"role first", []string{msgRole, msgText, msgEnd, msgCount}, "end_turn", "hello", 1},
		{"last delta with finish", []string{msgText, single}, "end_turn", "hellohello", 1},
		{"separate usage repeated", []string{msgText, msgText, msgEnd, msgCount, msgCount}, "end_turn", "hellohello", 1},
		{"reasoning then text", []string{reason, msgText, msgEnd, msgCount}, "end_turn", "hello", 2},
		{"parallel tools in first frame", []string{tools, strings.Replace(msgEnd, "stop", "tool_calls", 1), msgCount}, "tool_use", "", 2},
		{"truncated", []string{msgText, strings.Replace(msgEnd, "stop", "length", 1), msgCount}, "max_tokens", "hello", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, u, body := runChatAsMessages(t, append(tc.frames, "[DONE]"), nil)
			require.False(t, info.UsagePendingReview)
			assert.Equal(t, types.RelayFormatOpenAI, info.GetFinalRequestRelayFormat())
			assert.Equal(t, 7630, u.PromptTokens)
			assert.Equal(t, 5019, u.PromptTokensDetails.CachedTokens)
			var text strings.Builder
			var events []string
			start, stop := make(map[int]bool), make(map[int]bool)
			for _, frame := range strings.Split(strings.TrimSpace(body), "\n\n") {
				name, data, ok := strings.Cut(frame, "\ndata: ")
				require.True(t, ok)
				ev := gjson.Parse(data)
				kind := ev.Get("type").String()
				require.Equal(t, "event: "+kind, name)
				events = append(events, kind)
				idx := int(ev.Get("index").Int())
				switch kind {
				case "content_block_start":
					require.False(t, start[idx])
					start[idx] = true
				case "content_block_stop":
					require.True(t, start[idx] && !stop[idx])
					stop[idx] = true
				case "content_block_delta":
					require.True(t, start[idx] && !stop[idx])
					if tc.stop == "tool_use" {
						assert.Equal(t, "input_json_delta", ev.Get("delta.type").String())
						assert.Equal(t, "{}", ev.Get("delta.partial_json").String())
					}
					text.WriteString(ev.Get("delta.text").String())
				case "message_delta":
					assert.Equal(t, tc.stop, ev.Get("delta.stop_reason").String())
					assert.EqualValues(t, 7630, ev.Get("usage.input_tokens").Int())
					assert.EqualValues(t, 5019, ev.Get("usage.cache_read_input_tokens").Int())
					assert.EqualValues(t, 16, ev.Get("usage.output_tokens").Int())
				}
			}
			require.GreaterOrEqual(t, len(events), 3)
			assert.Equal(t, "message_start", events[0])
			assert.Equal(t, []string{"message_delta", "message_stop"}, events[len(events)-2:])
			for _, name := range []string{"message_start", "message_delta", "message_stop"} {
				assert.Equal(t, 1, strings.Count(body, "event: "+name+"\n"), name)
			}
			if tc.stop == "tool_use" {
				assert.Equal(t, 2, strings.Count(body, "input_json_delta"))
				assert.Contains(t, body, `"id":"tc0"`)
				assert.Contains(t, body, `"id":"tc1"`)
			}
			assert.Len(t, start, tc.blocks)
			assert.Equal(t, start, stop)
			assert.Equal(t, tc.text, text.String())
			assert.True(t, info.StreamStatus.CompletedChatTurn())
			assert.Equal(t, "flushed", info.StreamStatus.DeliverySnapshot().TerminalWrite)
		})
	}
}

func TestChatMessagesTerminalFailure(t *testing.T) {
	info, u, body := runChatAsMessages(t, []string{msgText, msgEnd, msgCount, "[DONE]"}, func(w gin.ResponseWriter) gin.ResponseWriter { return &closingChatWriter{w, "event: message_stop"} })
	assert.Equal(t, "failed", info.StreamStatus.DeliverySnapshot().TerminalWrite)
	assert.False(t, info.StreamStatus.CompletedChatTurn())
	assert.NotContains(t, body, "event: message_stop")
	assert.False(t, info.UsagePendingReview)
	assert.Equal(t, 5019, u.PromptTokensDetails.CachedTokens)
}

func TestChatMessagesInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tail    []string
		pending bool
	}{
		{"EOF", nil, true},
		{"missing finish", []string{"[DONE]"}, true},
		{"usage received before EOF", []string{msgEnd, msgCount}, false},
		{"conflicting usage", []string{msgEnd, msgCount, strings.Replace(msgCount, "5019", "305", 1), "[DONE]"}, true},
		{"upstream error", []string{msgEnd, msgCount, `{"error":{"message":"failed"}}`, "[DONE]"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, u, body := runChatAsMessages(t, append([]string{msgText, msgText}, tc.tail...), nil)
			assert.False(t, info.StreamStatus.CompletedChatTurn())
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Equal(t, 1, strings.Count(body, "event: error"))
			assert.NotContains(t, body, "event: message_stop")
			if tc.pending {
				assert.Zero(t, u.PromptTokens)
				assert.Zero(t, u.CompletionTokens)
			} else {
				assert.Equal(t, types.RelayFormatOpenAI, info.GetFinalRequestRelayFormat())
				assert.Equal(t, 5019, u.PromptTokensDetails.CachedTokens)
			}
		})
	}
}

func TestChatMessagesNoInventedUsage(t *testing.T) {
	provisional := strings.Replace(msgText, `"choices":`, `"usage":{"prompt_tokens":111,"completion_tokens":1},"choices":`, 1)
	info, u, body := runChatAsMessages(t, []string{msgRole, provisional, msgEnd, "[DONE]"}, nil)
	require.True(t, info.UsagePendingReview)
	assert.Zero(t, u.PromptTokens)
	assert.Zero(t, u.CompletionTokens)
	assert.NotContains(t, body, `"prompt_tokens":111`)
	assert.NotContains(t, body, `"billing_usage"`)
	assert.Equal(t, "missing", info.StreamStatus.DeliverySnapshot().UsageSource)
	assert.Contains(t, body, "event: message_stop")
	assert.Equal(t, types.RelayFormat(types.RelayFormatClaude), info.GetFinalRequestRelayFormat())
}

func TestChatMessagesStreamWriteFailureKeepsLateUsage(t *testing.T) {
	info, u, body := runChatAsMessages(t, []string{msgText, msgText, msgEnd, msgCount, "[DONE]"}, func(w gin.ResponseWriter) gin.ResponseWriter {
		return &closingChatWriter{w, "event: content_block_delta"}
	})
	assert.NotContains(t, body, "event: message_stop")
	assert.False(t, info.StreamStatus.CompletedChatTurn())
	assert.False(t, info.UsagePendingReview)
	assert.Equal(t, 7630, u.PromptTokens)
	assert.Equal(t, 5019, u.PromptTokensDetails.CachedTokens)
	assert.Equal(t, types.RelayFormatOpenAI, info.GetFinalRequestRelayFormat())
}
